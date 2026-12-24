<script module lang="ts">
  type State = "synced" | "pending" | "exists" | "refused" | "failed" | "duplicate" | "invalid" | "no-ip";
  type DnsRecord = { name: string; container: string; state: State; detail: string; addresses: string[] };
  type Settings = { server: string; zone: string; key: string; algorithm: string; network: string; addresses: string[]; disabled: boolean };
  type Environment = { id: string; name: string };
  type Reply<T> = {
    byEnvironment: { environment: Environment; data: T }[];
    failedEnvironments: { environment: Environment; message: string }[];
  };
  type Status = { settings?: Settings; sync?: { zone: string; problem: string; records: DnsRecord[] } };
  declare const arcane: {
    call<T>(method: "status" | "sync" | "networks" | "save" | "secret", params?: object, options?: { environments: string[] }): Promise<Reply<T>>;
  };
</script>

<script lang="ts">
  import { onMount } from "svelte";

  const pageSize = 20;
  const states: Record<State, { label: string; tone: string }> = {
    synced: { label: "Synced", tone: "success" },
    pending: { label: "Pending", tone: "warning" },
    exists: { label: "Exists", tone: "info" },
    refused: { label: "Refused", tone: "destructive" },
    failed: { label: "Failed", tone: "destructive" },
    duplicate: { label: "Duplicate", tone: "destructive" },
    invalid: { label: "Invalid name", tone: "destructive" },
    "no-ip": { label: "No IP", tone: "muted-foreground" },
  };

  let status = $state.raw<Reply<Status>>();
  let errors = $state.raw<string[]>([]);
  let search = $state("");
  let selected = $state<State>();
  let page = $state(0);
  let busy = $state(false);
  let form = $state<Awaited<ReturnType<typeof readSettings>>>();

  const environments = $derived(status?.byEnvironment ?? []);
  const problems = $derived([...new Set([
    ...errors,
    ...(status?.failedEnvironments ?? []).map(({ environment, message }) => `${environment.name}: ${message}`),
    ...environments.flatMap(({ environment, data }) => data.sync?.problem ? [`${environment.name}: ${data.sync.problem}`] : []),
  ])]);
  const records = $derived(environments.flatMap(({ environment, data }) => (data.sync?.records ?? []).map((item) => {
    const zone = "." + data.sync!.zone;
    const inZone = item.name.endsWith(zone);
    return {
      ...item,
      environment,
      label: inZone ? item.name.slice(0, -zone.length) : trim(item.name),
      zone: inZone ? trim(zone) : "",
    };
  })).sort((a, b) => a.name.localeCompare(b.name)));
  const counts = $derived((Object.keys(states) as State[])
    .map((state) => ({ state, count: records.filter((item) => item.state === state).length }))
    .filter(({ state, count }) => count || state === selected));
  const matches = $derived(records.filter((item) => (!selected || item.state === selected)
    && [item.name, item.container, item.environment.name, ...item.addresses].some((value) => value.toLowerCase().includes(search.trim().toLowerCase()))));
  const current = $derived(Math.max(0, Math.min(page, Math.ceil(matches.length / pageSize) - 1)));
  const configured = $derived(environments.find(({ data }) => data.settings));
  const rows = $derived(matches.slice(current * pageSize, (current + 1) * pageSize));

  function trim(name: string) {
    return name.replace(/\.$/, "");
  }

  async function readSettings() {
    const networks = new Map<string, string[]>();
    try {
      for (const { environment, data } of (await arcane.call<{ networks: string[] }>("networks")).byEnvironment) {
        networks.set(environment.id, data.networks);
      }
    } catch (cause) {
      errors = [explain(cause)];
    }
    const shared = configured?.data.settings;
    return {
      server: shared?.server ?? "",
      zone: trim(shared?.zone ?? ""),
      key: trim(shared?.key ?? ""),
      secret: "",
      algorithm: trim(shared?.algorithm ?? "hmac-sha256"),
      environments: environments.map(({ environment, data: { settings } }) => ({
        ...environment,
        known: Boolean(settings),
        networks: [...new Set([...networks.get(environment.id) ?? [], settings?.network ?? ""])].filter(Boolean).sort(),
        // Once one environment is set up, others only join when chosen.
        source: (settings ? settings.disabled : shared) ? "off" : settings?.addresses.length ? "fixed" : "network:" + (settings?.network ?? ""),
        addresses: (settings?.addresses ?? []).join(", "),
      })),
    };
  }

  function explain(cause: unknown) {
    return cause instanceof Error ? cause.message : String(cause);
  }

  async function load() {
    try {
      status = await arcane.call<Status>("status");
      if (!form) errors = [];
    } catch (cause) {
      errors = [explain(cause)];
    }
  }

  async function sync() {
    busy = true;
    let failures: string[];
    try {
      const { failedEnvironments } = await arcane.call<unknown>("sync");
      failures = failedEnvironments.map(({ environment, message }) => `${environment.name}: ${message}`);
    } catch (cause) {
      failures = [explain(cause)];
    }
    await load();
    errors = [...errors, ...failures];
    busy = false;
  }

  async function save(event: SubmitEvent) {
    event.preventDefault();
    if (!form) return;
    busy = true;
    const { server, zone, key, algorithm } = form;
    const targets = form.environments.filter((item) => item.known || item.source !== "off");
    let secret = form.secret.trim();
    const failures = await Promise.all(targets.map(async (item) => {
      try {
        if (!secret && !item.known && configured) {
          const reply = await arcane.call<{ secret: string }>("secret", {}, { environments: [configured.environment.id] });
          secret = reply.byEnvironment[0]?.data.secret ?? "";
        }
        await arcane.call("save", {
          server: server.trim(),
          zone: zone.trim(),
          key: key.trim(),
          secret,
          algorithm,
          network: item.source.startsWith("network:") ? item.source.slice("network:".length) : "",
          addresses: item.source === "fixed" ? item.addresses.split(/[\s,]+/).filter(Boolean) : [],
          disabled: item.source === "off",
        }, { environments: [item.id] });
        return "";
      } catch (cause) {
        return `${item.name}: ${explain(cause)}`;
      }
    }));
    errors = failures.filter(Boolean);
    busy = false;
    if (errors.length) return;
    form = undefined;
    await sync();
  }

  onMount(() => {
    void load().then(async () => {
      if (environments.length && !environments.some(({ data }) => data.settings || data.sync)) form = await readSettings();
    });
    const timer = setInterval(load, 30_000);
    return () => clearInterval(timer);
  });
</script>

{#each problems as problem (problem)}
  <p role="alert">{problem}</p>
{/each}

{#if form}
  <form onsubmit={save}>
    <div class="list">
      <label class="row"><span>DNS server</span><input required placeholder="192.168.1.2" bind:value={form.server} /></label>
      <label class="row"><span>Zone</span><input required placeholder="home.example.com" bind:value={form.zone} /></label>
      <label class="row"><span>Key name</span><input required bind:value={form.key} /></label>
      <label class="row">
        <span>Secret</span>
        <input type="password" autocomplete="off" required={!configured} placeholder={configured ? "Unchanged" : ""} bind:value={form.secret} />
      </label>
      <label class="row">
        <span>Algorithm</span>
        <select bind:value={form.algorithm}>
          {#each ["hmac-sha256", "hmac-sha384", "hmac-sha512", "hmac-sha224", "hmac-sha1"] as algorithm (algorithm)}
            <option>{algorithm}</option>
          {/each}
        </select>
      </label>
    </div>
    <h2>Environments</h2>
    <div class="list">
      {#each form.environments as item (item.id)}
        <div class="row">
          <span>{item.name}</span>
          <div class="source">
            <select aria-label="Sync {item.name}" bind:value={item.source}>
              <option value="off">Don't sync</option>
              <option value="network:">All networks</option>
              {#each item.networks as network (network)}<option value="network:{network}">{network}</option>{/each}
              <option value="fixed">Fixed IP</option>
            </select>
            {#if item.source === "fixed"}
              <input aria-label="Fixed IP for {item.name}" required placeholder="192.168.1.10" bind:value={item.addresses} />
            {/if}
          </div>
        </div>
      {/each}
    </div>
    <footer>
      <button type="button" class="outline" onclick={() => { form = undefined; errors = []; }}>Cancel</button>
      <button class="primary" disabled={busy}>Save</button>
    </footer>
  </form>
{:else if status}
  <div class="toolbar">
    <label class="search">
      <svg aria-hidden="true" viewBox="0 0 24 24"><circle cx="11" cy="11" r="7" /><path d="m20 20-4-4" /></svg>
      <input type="search" aria-label="Search" placeholder="Search…" bind:value={search} oninput={() => (page = 0)} />
    </label>
    <div class="stats">
      {#each counts as { state, count } (state)}
        <button
          class="stat"
          style:--tone="var(--{states[state].tone})"
          aria-pressed={selected === state}
          onclick={() => { selected = selected === state ? undefined : state; page = 0; }}
        >
          <i></i><strong>{count}</strong>{states[state].label}
        </button>
      {/each}
    </div>
    <nav aria-label="Pagination">
      {#if matches.length}
        <span>{current * pageSize + 1}–{current * pageSize + rows.length} of {matches.length}</span>
      {/if}
      {#if matches.length > pageSize}
        <button class="icon ghost" aria-label="Previous page" disabled={!current} onclick={() => (page = current - 1)}>
          <svg aria-hidden="true" viewBox="0 0 24 24"><path d="m15 6-6 6 6 6" /></svg>
        </button>
        <button class="icon ghost" aria-label="Next page" disabled={(current + 1) * pageSize >= matches.length} onclick={() => (page = current + 1)}>
          <svg aria-hidden="true" viewBox="0 0 24 24"><path d="m9 6 6 6-6 6" /></svg>
        </button>
      {/if}
      <button class="primary sync" disabled={busy} onclick={sync}>
        <svg class:spin={busy} aria-hidden="true" viewBox="0 0 24 24"><path d="M21 10a9 9 0 1 0-2.5 8.2M21 4v6h-6" /></svg>
        {busy ? "Syncing…" : "Sync now"}
      </button>
      <button class="icon outline" aria-label="Settings" title="Settings" onclick={async () => (form = await readSettings())}>
        <svg aria-hidden="true" viewBox="0 0 24 24"><path d="M4 7h9M19 7h1M4 17h1M11 17h9" /><circle cx="16" cy="7" r="3" /><circle cx="8" cy="17" r="3" /></svg>
      </button>
    </nav>
  </div>
  <div class="table">
    <table>
      <thead>
        <tr><th>Name</th><th>Status</th>{#if environments.length > 1}<th>Environment</th>{/if}<th>IP address</th></tr>
      </thead>
      <tbody>
        {#each rows as item (`${item.environment.id}/${item.container}/${item.name}`)}
          <tr>
            <th scope="row" title={item.container}>{item.label}<span>{item.zone}</span></th>
            <td><span class="badge" style:--tone="var(--{states[item.state].tone})" title={item.detail || undefined}>{states[item.state].label}</span></td>
            {#if environments.length > 1}<td class="muted">{item.environment.name}</td>{/if}
            <td class="address">{item.addresses.join(", ") || "—"}</td>
          </tr>
        {:else}
          <tr><td class="empty" colspan="4">No records</td></tr>
        {/each}
      </tbody>
    </table>
  </div>
{/if}

<style>
  /* Sizes and colors follow Arcane's own table, toolbar and settings components. */
  :global(body) { padding: 0; }
  p[role="alert"] { margin: 0; padding: 0.75rem 1rem; border-bottom: 1px solid var(--border); color: var(--destructive); overflow-wrap: anywhere; }
  svg { width: 1rem; height: 1rem; flex: none; fill: none; stroke: currentColor; stroke-width: 2; stroke-linecap: round; stroke-linejoin: round; }

  .toolbar { display: flex; flex-wrap: wrap; align-items: center; gap: 0.5rem 0.75rem; padding: 0.75rem 1rem; }
  .toolbar button { box-shadow: none; }
  .search { position: relative; width: 16rem; color: var(--muted-foreground); }
  .search svg { position: absolute; left: 0.75rem; top: 0.625rem; }
  .toolbar .search input { padding-left: 2.25rem; }
  input, select {
    width: 100%;
    height: 2.25rem;
    padding: 0.25rem 0.75rem;
    border-radius: calc(var(--radius) - 2px);
    background: color-mix(in oklab, var(--input) 80%, transparent);
    color: var(--foreground);
  }
  option { background: var(--popover); color: var(--popover-foreground); }
  ::placeholder { color: var(--muted-foreground); opacity: 1; }

  .stats { display: flex; flex-wrap: wrap; gap: 0.25rem; }
  .toolbar .stat {
    display: flex;
    align-items: center;
    gap: 0.375rem;
    min-height: 1.75rem;
    padding: 0 0.5rem;
    background: none;
    color: var(--muted-foreground);
    font-size: 0.75rem;
  }
  .stat strong { color: var(--foreground); font-size: 0.875rem; font-weight: 600; font-variant-numeric: tabular-nums; }
  .stat i { width: 0.5rem; height: 0.5rem; border-radius: 50%; background: var(--tone); }
  .toolbar .stat:hover { background: color-mix(in oklab, var(--foreground) 5%, transparent); filter: none; }
  .toolbar .stat[aria-pressed="true"] {
    border-color: color-mix(in oklab, var(--primary) 30%, transparent);
    background: color-mix(in oklab, var(--primary) 10%, transparent);
  }

  nav { display: flex; align-items: center; gap: 0.25rem; margin-left: auto; color: var(--muted-foreground); }
  nav span { padding: 0 0.25rem; white-space: nowrap; font-variant-numeric: tabular-nums; }
  .icon { display: grid; place-items: center; width: 2.25rem; height: 2.25rem; padding: 0; }
  .ghost { background: none; color: var(--foreground); }
  .outline {
    border-color: color-mix(in oklab, var(--border) 80%, transparent);
    background: color-mix(in oklab, var(--card) 70%, transparent);
    color: var(--foreground);
  }
  .ghost:hover:enabled, .outline:hover:enabled { background: color-mix(in oklab, var(--accent) 50%, transparent); filter: none; }

  .table { padding: 0 0.5rem 0.5rem; overflow-x: auto; }
  table { width: 100%; border-collapse: collapse; }
  th, td { padding: 0.75rem 1rem; text-align: left; white-space: nowrap; }
  thead th {
    height: 2.5rem;
    padding-block: 0;
    background: color-mix(in oklab, var(--foreground) 5%, var(--background));
    color: var(--muted-foreground);
    font-size: 0.8125rem;
    font-weight: 500;
  }
  tr > :first-child { padding-left: 1.5rem; border-radius: var(--radius) 0 0 var(--radius); }
  tr > :last-child { padding-right: 1.5rem; border-radius: 0 var(--radius) var(--radius) 0; }
  tbody tr:not(:last-child) { border-bottom: 1px solid color-mix(in oklab, var(--border) 40%, transparent); }
  tbody tr > * { transition: background-color 150ms; }
  tbody tr:hover > :not(.empty) { background: color-mix(in oklab, var(--primary) 8%, transparent); }
  tbody th { font-weight: 500; }
  tbody th span, .muted { color: var(--muted-foreground); font-weight: 400; }
  .address { font-family: var(--font-mono, monospace); }
  tbody .empty { padding: 3rem; text-align: center; color: var(--muted-foreground); }
  .badge {
    display: inline-block;
    padding: 0.125rem 0.5rem;
    border: 1px solid color-mix(in oklab, var(--tone) 25%, transparent);
    border-radius: calc(var(--radius) - 4px);
    background: color-mix(in oklab, var(--tone) 10%, transparent);
    color: color-mix(in oklab, var(--tone) 75%, var(--foreground));
    font-size: 0.8125rem;
    line-height: 1.25rem;
    font-weight: 500;
  }

  form { display: grid; gap: 0.75rem; max-width: 56rem; margin: 0 auto; padding: 1.25rem; }
  h2 { margin: 0.75rem 0 0; font-size: 1rem; }
  .list { border: 1px solid color-mix(in oklab, var(--border) 70%, transparent); border-radius: var(--radius); }
  .row { display: grid; grid-template-columns: minmax(0, 1fr) minmax(12rem, 22rem); align-items: center; gap: 0.5rem 2rem; padding: 0.75rem 1.25rem; font-weight: 600; }
  .row + .row { border-top: 1px solid color-mix(in oklab, var(--border) 50%, transparent); }
  .row input, .row select { font-weight: 400; }
  .source { display: grid; gap: 0.5rem; }
  footer { display: flex; justify-content: flex-end; gap: 0.5rem; }
  footer button { min-height: 2.25rem; padding: 0 1rem; }
  .sync { display: flex; align-items: center; gap: 0.5rem; padding: 0 0.75rem; margin-left: 0.25rem; }
  .spin { animation: spin 1s linear infinite; }
  @keyframes spin { to { transform: rotate(360deg); } }
  .primary {
    border-color: color-mix(in oklab, var(--primary) 45%, transparent);
    background: color-mix(in oklab, var(--primary) 20%, transparent);
    color: var(--foreground);
  }

  @media (max-width: 44rem) {
    .search { width: 100%; }
    .row { grid-template-columns: minmax(0, 1fr); }
    tr > :nth-child(n + 3) { display: none; }
    tr > :nth-child(2) { border-radius: 0 var(--radius) var(--radius) 0; }
    th, td { white-space: normal; overflow-wrap: anywhere; }
    .badge { white-space: nowrap; }
  }
</style>

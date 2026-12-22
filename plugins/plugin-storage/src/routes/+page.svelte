<script module lang="ts">
  type Usage = { id: string; native: number; other: number; assets: number };
  type Scan = { target: string; packages: Usage[] };
  type Agent = { id: string; name: string };
  type Scans = {
    byEnvironment: { environment: Agent; data: Scan }[];
    failedEnvironments: { environment: Agent; message: string }[];
  };
  declare const arcane: {
    context: { target: string };
    call(method: "scan"): Promise<Scans>;
  };
</script>

<script lang="ts">
  import { onMount } from "svelte";

  let compact = $state(true);
  const categories = [
    { key: "native", name: "Current platform", color: "var(--primary)" },
    { key: "other", name: "Other platforms", color: "var(--info)" },
    { key: "assets", name: "Assets & metadata", color: "var(--success)" },
  ] as const;

  let scans = $state<Scans>();
  let loading = $state(false);
  let error = $state("");
  let filter = $state("");
  const agents = $derived((scans?.byEnvironment ?? []).map(({ environment, data }) => ({
    ...environment, target: data.target, count: data.packages.length,
    bytes: data.packages.reduce((sum, item) => sum + size(item), 0),
  })).sort((a, b) => b.bytes - a.bytes));
  const packages = $derived.by(() => {
    const totals = new Map<string, Usage>();
    for (const item of (scans?.byEnvironment ?? []).flatMap(({ data }) => data.packages)) {
      const prior = totals.get(item.id) ?? { id: item.id, native: 0, other: 0, assets: 0 };
      totals.set(item.id, {
        id: item.id,
        native: prior.native + item.native,
        other: prior.other + item.other,
        assets: prior.assets + item.assets,
      });
    }
    return [...totals.values()];
  });
  const breakdown = $derived(categories.map((part) => ({
    ...part, bytes: packages.reduce((sum, item) => sum + item[part.key], 0),
  })));
  const total = $derived(breakdown.reduce((sum, part) => sum + part.bytes, 0));
  const rows = $derived(packages.filter((item) => item.id.includes(filter.trim().toLowerCase()))
    .sort((a, b) => size(b) - size(a)));

  function size(item: Usage) {
    return item.native + item.other + item.assets;
  }

  function format(bytes: number) {
    const units = ["B", "KiB", "MiB", "GiB", "TiB"];
    let unit = 0;
    while (bytes >= 1024 && unit < units.length - 1) {
      bytes /= 1024;
      unit++;
    }
    return bytes.toFixed(unit ? 1 : 0) + " " + units[unit];
  }

  async function refresh() {
    loading = true;
    error = "";
    try {
      scans = await arcane.call("scan");
    } catch (cause) {
      error = cause instanceof Error ? cause.message : String(cause);
    } finally {
      loading = false;
    }
  }

  onMount(() => {
    compact = arcane.context.target === "dashboard.widget";
    void refresh();
  });
</script>

<header>
  <div class="summary" aria-live="polite">
    {#if scans}
      <strong>{format(total)}</strong>
      <span>{packages.length} {packages.length === 1 ? "plugin" : "plugins"}</span>
      <span>{agents.length} {agents.length === 1 ? "agent" : "agents"}</span>
    {:else}
      <span>{loading ? "Scanning plugin files…" : "Plugin files"}</span>
    {/if}
  </div>
  <button onclick={refresh} disabled={loading}>
    <svg aria-hidden="true" viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
      <path d="M21 10a9 9 0 1 0-2.5 8.2M21 4v6h-6"/>
    </svg>
    {loading ? "Scanning…" : "Rescan"}
  </button>
</header>

{#if error}
  <p role="alert">Could not scan plugin files. {error}</p>
{/if}
{#each scans?.failedEnvironments ?? [] as failure (failure.environment.id)}
  <p role="alert">{failure.environment.name}: {failure.message}</p>
{/each}
{#if scans && packages.length}
  <div class="meter" aria-hidden="true">
    {#each breakdown as part (part.key)}
      {#if part.bytes}
        <span style:background={part.color} style:flex-grow={part.bytes}></span>
      {/if}
    {/each}
  </div>
  <dl>
    {#each breakdown as part (part.key)}
      <div>
        <dt><span style:background={part.color}></span>{part.name}</dt>
        <dd>{format(part.bytes)}</dd>
      </div>
    {/each}
  </dl>

  <section>
    <h2>Agents</h2>
    <table>
      <thead><tr><th>Agent</th><th>Platform</th><th>Plugins</th><th>Total</th></tr></thead>
      <tbody>
        {#each agents as agent (agent.id)}
          <tr>
            <th scope="row">{agent.name}</th>
            <td><code>{agent.target}</code></td>
            <td>{agent.count}</td>
            <td>{format(agent.bytes)}</td>
          </tr>
        {/each}
      </tbody>
    </table>
  </section>

  {#if !compact}
    <section>
      <div class="toolbar">
        <h2>Installed plugins</h2>
        <input type="search" aria-label="Filter plugins" placeholder="Filter plugins…" bind:value={filter} />
      </div>
      <table>
        <thead>
          <tr><th>Plugin</th>{#each categories as part (part.key)}<th>{part.name}</th>{/each}<th>Total</th></tr>
        </thead>
        <tbody>
          {#each rows as item (item.id)}
            <tr>
              <th scope="row">{item.id}</th>
              {#each categories as part (part.key)}<td>{format(item[part.key])}</td>{/each}
              <td>{format(size(item))}</td>
            </tr>
          {:else}
            <tr><td colspan="5">No matching plugins</td></tr>
          {/each}
        </tbody>
      </table>
    </section>
  {/if}
{:else if scans}
  <p>No plugin files found.</p>
{/if}

<style>
  header, .summary, button, .toolbar, dt, dl > div {
    display: flex;
    align-items: center;
    gap: 0.5rem;
  }
  header, .toolbar, dl > div { justify-content: space-between; }
  .summary, .toolbar { flex-wrap: wrap; gap: 0.375rem 0.75rem; }
  .summary, dt, thead, td { color: var(--muted-foreground); }
  strong, dd, td { font-variant-numeric: tabular-nums; }
  strong { font-size: 1.5rem; line-height: 2rem; font-weight: 600; color: var(--card-foreground); }
  code {
    padding: 0.125rem 0.375rem;
    border-radius: calc(var(--radius) - 6px);
    background: var(--muted);
    font-size: 0.75rem;
  }
  button {
    padding: 0.375rem 0.625rem;
    min-height: 2rem;
    border-radius: calc(var(--radius) - 6px);
    border-color: color-mix(in srgb, var(--primary) 35%, transparent);
    color: var(--foreground);
    background: color-mix(in srgb, var(--primary) 12%, transparent);
  }
  button:hover:enabled { background: color-mix(in srgb, var(--primary) 20%, transparent); }
  p[role="alert"] { color: var(--destructive); overflow-wrap: anywhere; }
  .meter { display: flex; gap: 2px; height: 0.5rem; margin: 1rem 0; }
  .meter span { min-width: 4px; border-radius: 1rem; }
  dl { display: grid; gap: 0.5rem; margin: 0; }
  dt span { width: 0.5rem; height: 0.5rem; border-radius: 50%; }
  dd, th, td:last-child { font-weight: 500; margin: 0; }
  td:last-child { color: var(--card-foreground); }
  @media (min-width: 42rem) {
    dl { grid-template-columns: repeat(3, 1fr); gap: 1rem; }
    dl > div { justify-content: start; flex-wrap: wrap; gap: 0.125rem 0.75rem; }
  }
  section { margin-top: 1.25rem; border-top: 1px solid var(--border); padding-top: 1.25rem; }
  h2 { margin: 0; font-size: 1rem; }
  input { width: min(100%, 16rem); }
  table { width: 100%; border-collapse: collapse; margin-top: 0.75rem; }
  td, th { padding: 0.75rem 0; text-align: right; }
  thead tr, tbody tr:not(:last-child) { border-bottom: 1px solid var(--border); }
  td, th + th { padding-left: 1rem; white-space: nowrap; }
  th:first-child, [colspan] { text-align: left; overflow-wrap: anywhere; }
  @media (max-width: 44rem) {
    tr > :not(:first-child, :last-child) { display: none; }
  }
</style>

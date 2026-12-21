<script module lang="ts">
  type Usage = { id: string; native: number; other: number; assets: number };
  type Scan = { target: string; packages: Usage[] };
  declare const arcane: {
    context: { target: string };
    call(method: "scan"): Promise<Scan | { error: string }>;
  };
</script>

<script lang="ts">
  import { onMount } from "svelte";

  let compact = $state(true);
  const categories = [
    { key: "native", name: "This platform", color: "var(--primary)" },
    { key: "other", name: "Other platforms", color: "var(--info)" },
    { key: "assets", name: "Other files", color: "var(--success)" },
  ] as const;

  let scan = $state<Scan>();
  let loading = $state(false);
  let error = $state("");
  let filter = $state("");
  const packages = $derived(scan?.packages ?? []);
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
    if (bytes < 1024) return bytes + " B";
    if (bytes < 1024 ** 2) return (bytes / 1024).toFixed(1) + " KiB";
    return (bytes / 1024 ** 2).toFixed(1) + " MiB";
  }

  async function refresh() {
    loading = true;
    error = "";
    try {
      const result = await arcane.call("scan");
      if ("error" in result) throw new Error(result.error);
      scan = result;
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
  <div aria-live="polite">
    {#if scan}
      <strong>{format(total)}</strong>
      <p>{packages.length} {packages.length === 1 ? "plugin" : "plugins"} · {scan.target}</p>
    {:else}
      <strong>Plugin files</strong>
    {/if}
  </div>
  <button onclick={refresh} disabled={loading}>{loading ? "Scanning…" : "Rescan"}</button>
</header>

{#if error}
  <p role="alert">Could not scan plugin files. {error}</p>
{/if}
{#if scan && packages.length}
  <div class="meter" aria-hidden="true">
    {#each breakdown as part (part.key)}
      <span style:background={part.color} style:flex-grow={part.bytes}></span>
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
  {#if !compact}
    <section>
      <input type="search" aria-label="Filter plugins" placeholder="Filter plugins…" bind:value={filter} />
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
{:else if scan}
  <p>No plugin files found.</p>
{/if}

<style>
  header, dl > div, dt { display: flex; align-items: center; gap: 0.5rem; }
  header, dl > div { justify-content: space-between; }
  strong { font-size: 1.75rem; line-height: 1.2; letter-spacing: -0.03em; }
  p, dd { margin: 0; }
  p[role="alert"] { color: var(--destructive); margin-top: 1rem; overflow-wrap: anywhere; }
  .meter { display: flex; height: 0.75rem; margin: 1.125rem 0; overflow: hidden; border-radius: var(--radius); }
  dl { display: grid; gap: 0.5rem; margin: 0; }
  dt span { width: 0.625rem; height: 0.625rem; border-radius: 50%; }
  dd, td { font-variant-numeric: tabular-nums; }
  section { margin-top: 1.5rem; overflow-x: auto; }
  input { width: min(100%, 18rem); }
  table { width: 100%; border-collapse: collapse; margin-top: 0.75rem; }
  td, th { padding: 0.625rem 0; text-align: right; border-bottom: 1px solid var(--border); font-weight: 500; }
  td, th + th { padding-left: 1rem; white-space: nowrap; }
  thead { color: var(--muted-foreground); font-size: 0.8rem; }
  th:first-child, [colspan] { text-align: left; overflow-wrap: anywhere; }
</style>

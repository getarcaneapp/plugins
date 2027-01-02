<script module lang="ts">
  type Environment = { id: string; name: string };
  type Container = { name: string; project: string; image: string; imageId?: string; state: string; labelOptOut: boolean };
  type Status = {
    settings: { exclude: string; dryRun: boolean };
    containers: Container[] | null;
    lastRun?: { at: string; summary: string; errors: string[] | null };
  };
  type Reply = {
    byEnvironment: { environment: Environment; data: Status }[];
    failedEnvironments: { environment: Environment; message: string }[];
  };
  declare const arcane: {
    call(method: "status"): Promise<Reply>;
    call(method: "save" | "run", params: object, options: { environments: string[] }): Promise<unknown>;
  };
</script>

<script lang="ts">
  import * as Alert from "@getarcaneapp/ui/alert";
  import { ArcaneButton } from "@getarcaneapp/ui/arcane-button";
  import { Badge } from "@getarcaneapp/ui/badge";
  import { Label } from "@getarcaneapp/ui/label";
  import * as Select from "@getarcaneapp/ui/select";
  import { Switch } from "@getarcaneapp/ui/switch";
  import * as Table from "@getarcaneapp/ui/table";
  import * as Tooltip from "@getarcaneapp/ui/tooltip";
  import { onMount } from "svelte";

  import "../app.css";

  let reply = $state.raw<Reply>();
  let activeId = $state("");
  let excluded = $state.raw<string[]>([]);
  let dryRun = $state(false);
  let busy = $state(false);
  let error = $state("");
  let notice = $state("");

  const environments = $derived(reply?.byEnvironment ?? []);
  const active = $derived(environments.find(({ environment }) => environment.id === activeId) ?? environments[0]);
  const containers = $derived(active?.data.containers ?? []);
  const lastRun = $derived(active?.data.lastRun);
  const errors = $derived([
    error,
    ...(reply?.failedEnvironments ?? []).map(({ environment, message }) => `${environment.name}: ${message}`),
    ...(lastRun?.errors ?? []).map((message) => `Last run: ${message}`),
  ].filter(Boolean));
  const message = $derived(notice || (lastRun ? `Last run (${new Date(lastRun.at).toLocaleTimeString()}): ${lastRun.summary}` : ""));

  function included({ name, project }: Container) {
    return !excluded.includes(name) && (!project || !excluded.includes(project));
  }

  function toggle({ name, project }: Container, on: boolean) {
    if (on) {
      const next = excluded.filter((item) => item !== name && item !== project);
      if (project && excluded.includes(project)) {
        for (const other of containers) {
          if (other.project === project && other.name !== name && !other.labelOptOut && !next.includes(other.name)) {
            next.push(other.name);
          }
        }
      }
      excluded = next;
    } else if (!excluded.includes(name)) {
      excluded = [...excluded, name];
    }
    notice = "Unsaved changes.";
  }

  function select(id: string) {
    activeId = id;
    notice = "";
    dryRun = active?.data.settings.dryRun ?? false;
    excluded = (active?.data.settings.exclude ?? "").split(",").map((item) => item.trim()).filter(Boolean);
  }

  async function attempt(action: () => Promise<void>) {
    busy = true;
    error = "";
    try {
      await action();
    } catch (cause) {
      notice = "";
      error = (cause as Error)?.message || String(cause);
    } finally {
      busy = false;
    }
  }

  function assertCallOk(result: unknown) {
    if (result && typeof result === "object" && "failedEnvironments" in result) {
      const failed = (result as { failedEnvironments?: Reply["failedEnvironments"] }).failedEnvironments;
      if (Array.isArray(failed) && failed.length > 0) {
        throw new Error(failed.map(({ environment, message }) => `${environment.name}: ${message}`).join("; "));
      }
    }
  }

  async function load() {
    reply = await arcane.call("status");
    select(active?.environment.id ?? "");
  }

  async function store() {
    const envId = active?.environment.id;
    if (!envId) return;
    assertCallOk(await arcane.call("save", { exclude: excluded.toSorted().join(","), dryRun }, { environments: [envId] }));
  }

  async function save() {
    await store();
    await load();
    notice = "Saved.";
  }

  async function run() {
    const envId = active?.environment.id;
    if (!envId) return;
    notice = "Starting update activity…";
    await store();
    assertCallOk(await arcane.call("run", {}, { environments: [envId] }));
    notice = "Update activity queued. Check Activities or select Refresh.";
  }

  onMount(() => void attempt(load));
</script>

<Tooltip.Provider>
  <main class="flex flex-col gap-4 p-5">
    <header class="flex flex-wrap items-center justify-between gap-3">
      <div class="flex flex-wrap items-center gap-4">
        {#if environments.length > 1}
          <Select.Root type="single" disabled={busy} bind:value={() => active?.environment.id ?? "", select}>
            <Select.Trigger class="w-48" aria-label="Environment"><span>{active?.environment.name}</span></Select.Trigger>
            <Select.Content>
              {#each environments as { environment } (environment.id)}
                <Select.Item value={environment.id} label={environment.name} />
              {/each}
            </Select.Content>
          </Select.Root>
        {/if}
        <div class="flex items-center gap-2">
          <Switch id="dry-run" disabled={busy || !active} bind:checked={() => dryRun, (on) => { dryRun = on; notice = "Unsaved changes."; }} />
          <Label for="dry-run">Dry run</Label>
        </div>
      </div>
      <div class="flex flex-wrap items-center gap-2">
        <ArcaneButton action="refresh" disabled={busy} onclick={() => attempt(load)} />
        <ArcaneButton action="save" tone="outline" disabled={busy || !active} onclick={() => attempt(save)} />
        <ArcaneButton action="start" customLabel="Run now" disabled={busy || !active} onclick={() => attempt(run)} />
      </div>
    </header>

    {#each errors as text, index (index)}
      <Alert.Root variant="destructive-subtle" size="sm">
        <Alert.Description class="wrap-anywhere">{text}</Alert.Description>
      </Alert.Root>
    {/each}
    <p class="text-muted-foreground empty:hidden" aria-live="polite">{message}</p>

    <Table.Root>
      <Table.Header>
        <Table.Row>
          <Table.Head>Container</Table.Head>
          <Table.Head class="max-md:hidden">Stack</Table.Head>
          <Table.Head class="max-md:hidden">Image</Table.Head>
          <Table.Head>State</Table.Head>
          <Table.Head class="text-right">Update</Table.Head>
        </Table.Row>
      </Table.Header>
      <Table.Body>
        {#each containers as container (container.name)}
          <Table.Row variant="static">
            <Table.Cell class="font-medium whitespace-normal wrap-anywhere">{container.name}</Table.Cell>
            <Table.Cell class="text-muted-foreground max-md:hidden">{container.project || "-"}</Table.Cell>
            <Table.Cell class="font-mono whitespace-normal wrap-anywhere text-muted-foreground max-md:hidden" title={container.imageId}>{container.image}</Table.Cell>
            <Table.Cell><Badge variant="gray" size="sm">{container.state}</Badge></Table.Cell>
            <Table.Cell class="text-right">
              {#if container.labelOptOut}
                <Badge variant="amber" size="sm">Label opt-out</Badge>
              {:else}
                <Switch
                  class="align-middle"
                  aria-label="Update {container.name}"
                  disabled={busy}
                  bind:checked={() => included(container), (on) => toggle(container, on)}
                />
              {/if}
            </Table.Cell>
          </Table.Row>
        {:else}
          <Table.Row variant="static">
            <Table.Cell colspan={5} class="h-32 text-center text-muted-foreground">
              {#if busy && !reply}
                Loading stopped containers…
              {:else if active}
                No stopped containers on this environment.
              {:else}
                No environments available.
              {/if}
            </Table.Cell>
          </Table.Row>
        {/each}
      </Table.Body>
    </Table.Root>

    <footer class="flex flex-wrap items-center gap-x-1 text-xs text-muted-foreground">
      Source &amp; issues:
      <ArcaneButton
        action="base"
        tone="link"
        size="sm"
        class="text-xs"
        href="https://github.com/OtterBoops/arcane-update-stopped"
        target="_blank"
        rel="noopener noreferrer"
        customLabel="OtterBoops/arcane-update-stopped"
      />
    </footer>
  </main>
</Tooltip.Provider>

import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdirSync, readdirSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { strFromU8, unzipSync } from "fflate";
import { parse } from "yaml";

function buildPlugin(id: string) {
  const zip = `build/${id}.zip`;
  execFileSync(
    "arcane-cli",
    ["plugin", "build", `plugins/${id}`, "--target", "linux-amd64,linux-arm64", "-o", zip],
    {
      stdio: "inherit",
    },
  );

  const archive = readFileSync(zip);
  const files = unzipSync(archive, { filter: (file) => file.name === "plugin.yaml" });
  const source = files["plugin.yaml"];
  if (!source) throw new Error(`Missing plugin.yaml in ${zip}`);

  const manifest: unknown = parse(strFromU8(source));
  if (!manifest || typeof manifest !== "object" || !("id" in manifest)) {
    throw new Error(`Missing plugin ID in ${zip}`);
  }
  if (manifest.id !== id) throw new Error(`Expected plugin ID "${id}", got "${manifest.id}"`);

  const sha256 = createHash("sha256").update(archive).digest("hex");
  const packageUrl = `${id}-${sha256}.zip`;
  renameSync(zip, `build/${packageUrl}`);
  return { ...manifest, packageUrl, sha256 };
}

rmSync("build", { recursive: true, force: true });
mkdirSync("build");

const plugins = readdirSync("plugins", { withFileTypes: true })
  .filter((entry) => entry.isDirectory())
  .map((entry) => entry.name)
  .sort()
  .map(buildPlugin);

const registry = { name: "Arcane Community Plugins", version: "1", plugins };
writeFileSync("build/index.json", JSON.stringify(registry, null, 2));
writeFileSync("build/_redirects", "/ /index.json 200\n");

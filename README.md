# Arcane Community Plugins

Add [https://plugins.getarcane.app](https://plugins.getarcane.app) in Arcane’s plugin registry settings. The store lists the plugins in this repository.

**Only install or build plugins you trust.** Building a plugin runs its code to read its manifest. Installed plugins run as native processes on Arcane and its agents.

## Contributing

Put each plugin in `plugins/<id>/`. The folder name must match the ID registered in Go. Include any UI assets alongside the source. See the [plugin guides](https://getarcane.app/docs/plugins).

## Building the registry

Install Vite+ and Go 1.27.5 or newer. Make sure `arcane-cli plugin build` is available on your PATH.

```sh
vp install
vp run generate
vp exec wrangler deploy --dry-run
```

The build produces `build/index.json` and one ZIP per plugin containing Linux AMD64 and ARM64 executables. The index includes the SHA-256 digest of each ZIP. Generated files stay out of Git.

## Deployment

Depot validates pull requests. On `main`, a separate job deploys the built assets to Cloudflare Workers using the production environment’s `CLOUDFLARE_WORKERS_API_TOKEN` and `CLOUDFLARE_ACCOUNT_ID` secrets. The workflow builds the CLI and SDK from `getarcaneapp/arcane` on `main` by default. Set the repository variable `ARCANE_REF` to select a branch, tag or commit with native plugin support.

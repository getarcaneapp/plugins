import adapter from "@sveltejs/adapter-static";
import { sveltekit } from "@sveltejs/kit/vite";
import { defineConfig } from "vite";

export default defineConfig({
  plugins: [
    sveltekit({
      adapter: adapter({ pages: "dist" }),
      embedded: true,
      version: { pollInterval: 0 },
      output: { bundleStrategy: "inline" },
      paths: { relative: false },
    }),
  ],
});

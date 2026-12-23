import { existsSync } from "node:fs";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import starlight from "@astrojs/starlight";
import { defineConfig } from "astro/config";
import mermaid from "astro-mermaid";
import starlightAutoSidebar from "starlight-auto-sidebar";
import starlightLinksValidator from "starlight-links-validator";
import {
  thirdPartyNotices as notices,
  packageRoot,
  viteBundleInputs,
  viteRuntimeGeneratedCode,
} from "../../scripts/third-party-notices.ts";
import { repoPaths } from "./repo-paths.ts";

function section(label, directory) {
  const items = [{ autogenerate: { directory } }];
  const reference = `${directory}/reference`;
  if (existsSync(new URL(`./src/content/docs/${reference}`, import.meta.url))) {
    items.push({ label: "Reference", items: [{ autogenerate: { directory: reference } }] });
  }
  return { label, items };
}

function thirdPartyNotices() {
  const site = fileURLToPath(new URL(".", import.meta.url));
  const astro = packageRoot("astro", site);
  const vite = packageRoot("vite", astro);
  const starlightRoot = packageRoot("@astrojs/starlight", site);
  const expressiveCode = packageRoot(
    "expressive-code",
    packageRoot("rehype-expressive-code", packageRoot("astro-expressive-code", starlightRoot))
  );
  const GENERATED_CODE = [
    { id: /^astro:scripts\/page\.js$/, packages: [astro, packageRoot("astro-mermaid", site)] },
    { id: /^\0virtual:astro:/, packages: [astro] },
    { id: /^\0virtual:starlight\//, packages: [starlightRoot] },
    viteRuntimeGeneratedCode(vite),
    { id: /^\0rolldown\/runtime\.js$/, packages: [packageRoot("rolldown", vite)] },
    {
      id: /^_astro\/ec\.[^/]+\.(js|css)$/,
      packages: [
        "@expressive-code/core",
        "@expressive-code/plugin-frames",
        "@expressive-code/plugin-shiki",
        "@expressive-code/plugin-text-markers",
      ].map((name) => packageRoot(name, expressiveCode)),
    },
  ];
  const inputs = new Set();
  let root = "";
  return {
    name: "third-party-notices",
    hooks: {
      "astro:config:setup": ({ command, updateConfig }) => {
        if (command !== "build") return;
        updateConfig({
          vite: {
            plugins: [
              {
                name: "third-party-notices-inputs",
                apply: "build",
                configResolved(config) {
                  root = config.root;
                },
                async generateBundle(_options, bundle) {
                  if (this.environment.name !== "client") return;
                  for (const input of await viteBundleInputs(this, bundle, root, GENERATED_CODE)) {
                    inputs.add(input);
                  }
                },
              },
            ],
          },
        });
      },
      "astro:build:done": async ({ dir }) => {
        if (existsSync(new URL("pagefind", dir))) {
          inputs.add(join(packageRoot("pagefind", starlightRoot), "package.json"));
        }
        await writeFile(new URL("THIRD_PARTY_NOTICES.txt", dir), await notices(inputs, root));
      },
    },
  };
}

export default defineConfig({
  site: repoPaths.docs_site,
  base: repoPaths.docs_base,
  cacheDir: "./.astro/cache",
  vite: { cacheDir: "./.astro/vite" },
  integrations: [
    mermaid({ autoTheme: true, enableLog: false }),
    starlight({
      title: "Legion",
      description:
        "Documentation for Legion, which runs coding agents on Dispatch issues; Dispatch, where those issues and every human decision live; and the Secrets Broker, which gives agents credentials a human approved.",
      social: [{ icon: "github", label: "GitHub", href: repoPaths.repository_url }],
      editLink: { baseUrl: repoPaths.docs_edit_base },
      sidebar: [
        { label: "Overview", items: ["index", "how-it-fits"] },
        section("Legion", "legion"),
        section("Dispatch", "dispatch"),
        section("Secrets Broker", "broker"),
        "contributing",
      ],
      plugins: [starlightLinksValidator(), starlightAutoSidebar()],
    }),
    thirdPartyNotices(),
  ],
});

# Legion documentation site

The source of the site GitHub Pages serves this repository at, <https://cybermonklabs.github.io/legion/>
today and derived from the repository the build runs in (`repo-paths.ts`, from
`.github/scripts/repo-paths.sh`): an [Astro Starlight](https://starlight.astro.build/)
site covering Legion, Dispatch and the Secrets Broker.
The Bazel target `//docs/site:build` builds the static site from its declared inputs, and the remote cache keeps the build, so a change that reaches none of them builds nothing.
In the `test-x86_64` job of `.github/workflows/ci.yaml`, `//docs/site:build_test` builds it on each pull request, merge group and train whose change reaches it, and `//docs/site:screenshots` runs every screenshot's checks in each merge group and train whose change reaches it: a pull request leaves it out, as its timeout is long.
`.github/workflows/docs-pages.yaml` builds it on each push to `main`, takes the screenshots the pages embed with `//docs/site:screenshots_publish`, adds them to the build and publishes that to GitHub Pages.

Of the pushes to `main` waiting at once, only the newest builds: the workflow's runs share one concurrency group keyed on the ref, which runs one at a time, keeps one run waiting and replaces that waiting run with the next arrival.
The site loses nothing by that, since each build covers the whole tree and so ends at the newest commit.
If a push's build fails, the site stays at the last one published until the next push deploys it again.

## Run it

It is a root Bun workspace, so the repository's `bun install` installs it. Building also needs Go
(for the reference generators) and Node.js 22.12 or newer (for Astro). From the repository root:

```sh
bun install
bun run docs:dev     # generate the reference pages, then serve with live reload
bun run docs:build   # generate the reference pages, then build into docs/site/dist/
```

In this directory, CI runs `bun run typecheck` as the test target `//docs/site:typecheck`; `bun run lint`
(Biome) is a person's to run, since CI's whole-tree `bunx biome check .`, the test target
`//.github/scripts:check_biome_tree`, already covers these files and no CI target runs this script.
That script is `biome check --error-on-warnings .`, while the whole-tree check carries no
`--error-on-warnings` and passes on a warning: so a Biome warning in this directory fails this
script and no longer fails CI, which is the strictness dispatch://INFRA-1413 gave up when it
deleted the duplicate lint step (measured first: these files carry no Biome diagnostic at all).
After the build, `.github/scripts/check-private-names.sh docs/site/dist` (from the repository
root) fails on any built page, caption or file name that names the private deployment repository
or the company, and on any built page or caption whose text names a private internal host.

## Links between pages

The site is served under `/legion/`, so every link to another page is root-absolute and includes
that base: a sibling page `[Documents](/legion/dispatch/documents/)`, the section's generated
reference `[Tools](/legion/dispatch/reference/tools/)`, the overview
`[How it fits together](/legion/how-it-fits/)`. `starlight-links-validator` fails the build on a
link that leads nowhere, on a missing heading, and on a relative link (`../documents/`): it either
refuses relative links (`errorOnRelativeLinks`, its default) or, with that off, never checks them.

## Layout

| Path | What it holds |
| --- | --- |
| `src/content/docs/` | The pages. Each section (`legion/`, `dispatch/`, `broker/`) builds its sidebar from its directory. |
| `src/content/docs/<section>/reference/` | Generated reference pages, rebuilt on every build and ignored by git. |
| `generators/` | The reference generators: `<section>-<name>.ts` or `.sh`, run by `scripts/generate.ts`. |
| `scripts/generate.ts` | Runs every generator before the build, under the contract it documents. |
| `scripts/build-binaries.sh` | Builds the Go binaries the generators run, for a build in the checkout; the Bazel build takes them from `:reference_binaries`. |
| `scripts/bazel-build.sh` | The command of `//docs/site:build`: builds the site from the declared inputs, then checks it. |
| `media/` | The scripts that make screenshots and narrated walkthroughs, and the walkthroughs' sources, with a README saying how to run and extend them. A section with a rig of its own keeps its scripts and sources in `media/<section>/` with a README of its own (`media/broker/`). Nothing here is published. |
| `public/media/` | Where those scripts' output goes, served at `/legion/media/`: the screenshots, which a run by hand writes here and each publication takes again (the broker's are committed), and the finished videos. |
| `astro.config.mjs` | Site URL and base, sidebar, and plugins (Mermaid, the link validator, sidebar labels). |

How to write a page, the generator contract and where media goes are on the published site's
[Contributing to these docs](https://cybermonklabs.github.io/legion/contributing/) page, whose source is
`src/content/docs/contributing.md`.

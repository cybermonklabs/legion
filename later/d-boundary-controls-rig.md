# First-half controls use D's driver runtime

The first reference workflow 52566004724 stopped before any host: `SyntaxError: Export named 'digestOfWords' not found in .../packages/envoy-client/src/host/identity.ts`.
It copied D's driver onto main's entire repository, whose product helper exports differ.
The reference plugin did not run; no reference outcome exists.

The corrected preparation uses D `efafa944cb8d90c4b6383408c1a90fd0cd6e53ed` as the driver runtime and `--base e513b78e3ce5e4e8634d380a7c1c4c6afdd88197` as the packed plugin of the first half.
The original records-on run 52566286199 did work directly on its own `ca10871684dcb8448c7228ff380c0e92161795f7` runtime and qualified the intended assertion. The redundant D-runtime variant was cancelled after those artifacts were read.
`HOST_RECORDS_UPGRADE_HALF=first` stops before switching to D's plugin.
The actual first-half receipt must bind basePlugin, its hash, generation1, complete setup and no upgrade; a source declaration alone gives no credit.

Corrected reference workflow: `e2a43f760e3f0d3629740cb6934f885a328c2815`, driver-on-rig `dddef0db0a9fb33b69149e612f9329c5c5c202a5`.
Cancelled redundant records-on workflow: `0789a4272353e0e04145be4ffbd2ba9287e02697`, driver-on-rig `4c22a37bd23c300d5481da72fb3e0aa0a1ff17e1`; no result counted.

`d-upgrade-boundary.py read` and `read-control` now accept `--rig`, independently of the packed base, and require explicit reviewed `--tested` commits.
Qualification verifies the parent against the rig AND the first-half base/plugin path, generation and session entry point against the separate packed-base declaration.
The reviewed driver archives and packs the base source itself; no independent rebuild of the package hash is claimed.
The driver stays on D's runtime during the reference first half but never loads its head plugin.

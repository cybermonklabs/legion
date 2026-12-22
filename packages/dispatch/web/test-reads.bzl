"""What a web unit-test module opens by path beside its imports."""

# Each entry names a module of the web lane's import graph (e2e/browser-imports.ts, stack "none"),
# from packages/dispatch, and what it reads at run time that its imports do not name: a file of
# this package, a `glob` pattern (a path holding `*`) or a label. The walk refuses a closure that
# holds a module calling a file or process API (READS_FILES in e2e/browser-imports.ts) with no
# entry here, so every such module is listed, with [] where it reads nothing of the tree (a
# process's /proc, a tool it starts). Each path a module's file or listing calls are given must be
# one the walk can resolve and its entry holds: a directory it lists, or a fixed directory with a
# computed part below it, with every file below it. A module with an entry may import a computed
# path, which its entry accounts for.
#
# WEB_LANE is every file the web lane held before it was split (packages/dispatch/BUILD.bazel's
# :web_unit_closure_srcs): the entry of a module that walks a directory tree, or reads files this
# table does not yet name one by one, so its directory's target holds what the lane held.
WEB_LANE = [":web_unit_closure_srcs"]

# The modules whose file calls are given only paths outside the tree, made by their callers or at
# run time (a temporary directory, /proc, a trace file the environment names), which the walk
# cannot resolve. Each also has an entry in WEB_READS: a path the walk does resolve is still held
# to it. Every module here must read no file of the tree by any path.
WEB_OUTSIDE = [
    # Lists and removes the temporary trees its arguments name.
    "../test-fixtures/src/remove-trees.ts",
    # Lists and sizes the directory its caller names: in its test, temporary trees it makes.
    "web/src/asset-sizes.ts",
]

_STYLES = ["web/src/styles.css"]

WEB_READS = {
    # Processes and /proc only.
    "../test-fixtures/src/deadline.ts": [],
    "../test-fixtures/src/host-tools.ts": [],
    "../test-fixtures/src/row-clock.ts": [],
    "../test-fixtures/src/temporary-directories.ts": [],
    # Removes the temporary trees its arguments name.
    "../test-fixtures/src/remove-trees.ts": [],
    # Writes only: a temporary tree of its own, or the trace file DRAFTS_TRACE names when set.
    "web/src/__tests__/asset-sizes.test.ts": [],
    "web/src/features/issue/useIssueDrafts.exploration.test.ts": [],
    # Lists only the directory its caller names: in its test, a temporary tree.
    "web/src/asset-sizes.ts": [],
    # Tailwind's theme sheet, out of the install.
    "web/src/theme/raw-color-pattern.ts": [],
    # The preload's colour tokens, and the modules that read the same sheet.
    "web/src/__tests__/setup.ts": _STYLES,
    "web/src/features/delivery/lib/colorScale.test.ts": _STYLES,
    "web/src/features/doc/requirement-marks.test.tsx": _STYLES,
    "web/src/features/issue-page/issue-page-drawn.test.tsx": _STYLES,
    "web/src/features/issue-page/words-scroll-fixtures.ts": _STYLES,
    "web/src/theme/color-tokens.test.ts": _STYLES,
    "web/src/theme/css-source.test.ts": _STYLES,
    "web/src/theme/page-colours.test.ts": _STYLES,
    "web/src/theme/styles-css-pin.test.ts": _STYLES,
    # The typeface's subset script and font.
    "web/src/fonts/inter/subset-script.ts": ["web/src/fonts/inter/subset.sh"],
    "web/src/fonts/inter/subset.test.ts": _STYLES + ["web/src/fonts/inter/InterVariable-subset.woff2"],
    # Fixtures of other packages, by the filegroups that export them to this package.
    "../proof-editor/src/lib.css": ["//packages/proof-editor:style_imports"],
    "web/src/__tests__/pmdoc-fixtures.ts": ["//packages/envoy/internal/dispatch/pmdoc:reads_dispatch"],
    "web/src/features/credentials/logic/signins.test.ts": ["//packages/contracts:reads_dispatch_web"],
    "web/src/features/doc/decision-blocks.test.ts": ["//packages/contracts:reads_dispatch_web"],
    "web/src/features/inbox/AskCard.test.tsx": ["//packages/contracts:reads_dispatch_web"],
    "web/src/features/inbox/inbox-counts.test.ts": ["//packages/envoy/internal/dispatch/api:reads_dispatch"],
    "web/src/features/issue/parent-status/status-change-fixtures.ts": ["//packages/envoy/internal/dispatch/api:reads_dispatch"],
    "web/src/features/refs/head-refs.test.ts": ["//packages/envoy/internal/dispatch/text:reads_dispatch"],
    # Fixtures of this package.
    "web/src/api/issue-pages.test.ts": ["e2e/acceptance/**"],
    "web/src/features/dashboard/tiles.test.ts": ["e2e/dashboard-seed.ts", "web/src/features/dashboard/fixtures/**"],
    # It lists its own directory (readdirSync of import.meta.dir), whose entries name its child
    # directories too, so its target holds the whole tree.
    "web/src/features/issue-page/page-words.test.ts": ["web/src/features/issue-page/**"],
    "web/src/theme/built-css-tokens.test.ts": ["web/src/theme/fixtures/**"],
    # Its rows test that the module each route entry names exists, by a path joined below web/src at
    # run time (existsSync(join(import.meta.dir, entry.module))): a listing of web/src, so its
    # target holds what the lane held.
    "web/src/route-table.test.ts": WEB_LANE,
    # They walk a directory tree, or read files by a list the table does not name one by one.
    "../envoy-client/test/approval-readers.ts": WEB_LANE,
    "web/src/__tests__/act-warnings.test.ts": WEB_LANE,
    "web/src/__tests__/clone-gate.test.ts": WEB_LANE,
    "web/src/__tests__/composer-census/composer-census.test.ts": WEB_LANE,
    "web/src/__tests__/composer-census/program.ts": WEB_LANE,
    "web/src/__tests__/composer-census/test-titles.ts": WEB_LANE,
    "web/src/precompressed-assets.test.ts": WEB_LANE,
    "web/src/precompressed-assets.ts": WEB_LANE,
    "web/src/__tests__/route-schema.ts": WEB_LANE,
    "web/src/api/answers-read-compat.test.ts": WEB_LANE,
    "web/src/api/corrected-post-families.test.ts": WEB_LANE,
    "web/src/components/AnchoredPanel.test.tsx": WEB_LANE,
    "web/src/components/control-bar-pages.test.ts": WEB_LANE,
    "web/src/components/one-definition.test.ts": WEB_LANE,
    "web/src/vite-config-load.test.ts": WEB_LANE,
    "web/src/features/issue-page/RowText.closure.test.ts": WEB_LANE,
    "web/src/features/issue-page/page-typeface.test.ts": WEB_LANE,
    "web/src/features/issue-page/shared-controls.tooltips.test.tsx": WEB_LANE,
    "web/src/features/refs/dashboard-pages-file.test.ts": WEB_LANE,
    "web/src/features/refs/surface-lists.test.ts": WEB_LANE,
    # Bun's lazy-load plugins read each module path the loader hands them.
    "web/src/features/margin/MarginColumn.load.test.tsx": WEB_LANE,
    "web/src/features/shell/DeploymentResilience.engine.test.tsx": WEB_LANE,
    "web/src/features/shell/keymap.test.ts": WEB_LANE,
    "web/src/theme/no-raw-colors.test.ts": WEB_LANE,
    "web/src/theme/text-on-background.test.ts": WEB_LANE,
    "web/src/theme/theme-colours.test.ts": WEB_LANE,
    "web/src/theme/theme-tokens.test.ts": WEB_LANE,
}

# The tests whose reads are the whole lane: they run in bun_test_web_wide (web-unit-groups.bzl).
WEB_WIDE_TESTS = sorted([
    module
    for module, reads in WEB_READS.items()
    if reads == WEB_LANE and (module.endswith(".test.ts") or module.endswith(".test.tsx"))
])

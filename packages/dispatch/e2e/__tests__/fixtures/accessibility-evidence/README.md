# Accessibility evidence, captured from real runs

Each file here is the output of a real run, cut by the procedure its section gives.
They are for the tests of the scan's gate (`e2e/__tests__/accessibility-gate.test.ts`) and of the evidence reader (`e2e/__tests__/accessibility-evidence.test.ts`), which read these files and never a result written by hand.

Captures 1 and 2 were captured for this change on 2026-12-04, at main `6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1`.
In their sections, `D` is a scratch directory made with `mktemp -d "$TMPDIR/infra7681-w0-d.XXXXXX"`, and `M` is a copy of that main made with `mktemp -d "$TMPDIR/infra7681-w0-main.XXXXXX"`.
Each cut ran in this directory.
In the shell that ran them, `jq` was a built-in jaq 3.1.1; `/usr/bin/jq` (jq-1.7) gives the same bytes for the cut of capture 1, and every check below ran with `/usr/bin/jq`.

Each file was then formatted with `bunx biome format --write axe-issue-artifact-light.json base-accessibility-report.json`, since `bunx biome check e2e` checks the format of the JSON files here too.
The format changes no value: `jq -S .` of each file is the same before and after it.

## `axe-issue-artifact-light.json`

A real axe result that holds a violation: the light scheme's scan of `issue-artifact`, run with `wcag22aa` added to the four tags of main.
The copy of main, and the throwaway edit that adds the tag in that copy alone:

```bash
git -C <the workspace> archive 6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1 | tar -x -C "$M"
cd "$M" && bun install
cd "$M/packages/dispatch" && sed -i 's/const AXE_TAGS = \["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"\];/const AXE_TAGS = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];/' e2e/accessibility.e2e.ts
bun run build:contracts && bun run build:web
```

The selection, listed first:

```bash
PLAYWRIGHT_BROWSERS_PATH=/legion/scratch/cache/ms-playwright bunx playwright test --config e2e/playwright.config.ts \
  --project=chromium --list e2e/accessibility.e2e.ts --grep ' issue-artifact has '
```

```text
Listing tests:
  [chromium] › accessibility.e2e.ts:65:3 › issue-artifact has no serious or critical accessibility violation in light or dark
Total: 1 test in 1 file
```

The row, once, with retries off and one worker, from `$M/packages/dispatch`:

```bash
DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin PLAYWRIGHT_BROWSERS_PATH=/legion/scratch/cache/ms-playwright \
  PLAYWRIGHT_JSON_OUTPUT_NAME="$D/capture.json" bunx playwright test --config e2e/playwright.config.ts \
  --project=chromium --retries=0 --workers=1 e2e/accessibility.e2e.ts --grep ' issue-artifact has ' --reporter=json
```

It exited 1, as expected: the row's gate fails on a serious finding, and `target-size` is serious.
The row failed on its first attempt, and it printed:

```text
A11Y route=issue-artifact scheme=light critical=0 serious=2 moderate=0 minor=0
A11Y route=issue-artifact scheme=dark critical=0 serious=2 moderate=0 minor=0
```

Its failure named four nodes, `target-size (serious) on issue-artifact in light at .p-3:nth-child(1) > ul > li:nth-child(1) > .gap-x-1.text-slate-500.dark\\:text-slate-400 > .underline.hover\\:text-sky-900.dark\\:hover\\:text-sky-300:nth-child(3)`, the same at `.p-3:nth-child(2)`, and both again in dark.

The cut, which keeps axe's `incomplete` list and empties `passes` and `inapplicable`:

```bash
jq -r '[.. | objects | select(.name? == "axe issue-artifact light.json") | .body][0]' "$D/capture.json" \
  | base64 -d | jq '{testEngine, toolOptions, violations, incomplete, passes: [], inapplicable: []}' \
  > axe-issue-artifact-light.json
```

It wrote 8,265 bytes; the format made them 8,097.
The checks, with what each printed:

```bash
jq -c '.toolOptions.runOnly' axe-issue-artifact-light.json
# {"type":"tag","values":["wcag2a","wcag2aa","wcag21a","wcag21aa","wcag22aa"]}
jq -c '[.violations[] | {id, impact, nodes: [.nodes[] | .impact]}]' axe-issue-artifact-light.json
# [{"id":"target-size","impact":"serious","nodes":["serious","serious"]}]
jq -c '[.incomplete[] | {id, nodes: (.nodes | length)}]' axe-issue-artifact-light.json
# [{"id":"label-content-name-mismatch","nodes":3}]
jq -c '{passes: (.passes | length), inapplicable: (.inapplicable | length)}' axe-issue-artifact-light.json
# {"passes":0,"inapplicable":0}
```

## `base-accessibility-report.json`

The browser lane's real report at that main: merge-group run [47238482667](https://github.com/cybermonklabs/legion/actions/runs/47238482667), whose head is `6fe28d84`, artifact `dispatch-browser-report-1`.
It is cut to the scan's suite and to the parts of each axe attachment that the reader reads:

```bash
gh run download 47238482667 --repo cybermonklabs/legion --name dispatch-browser-report-1 --dir "$D"
python3 - "$D/report.json" base-accessibility-report.json <<'PY'
import base64, json, sys
src, dst = sys.argv[1], sys.argv[2]
report = json.load(open(src))
def trim(node):
    if isinstance(node, dict):
        if node.get("contentType") == "application/json" and "body" in node and str(node.get("name", "")).startswith("axe "):
            axe = json.loads(base64.b64decode(node["body"]))
            keep = {k: axe[k] for k in ("testEngine", "toolOptions", "violations") if k in axe}
            keep.update({"incomplete": [], "passes": [], "inapplicable": []})
            node["body"] = base64.b64encode(json.dumps(keep).encode()).decode()
        for value in node.values():
            trim(value)
    elif isinstance(node, list):
        for value in node:
            trim(value)
out = {"config": {"version": report["config"].get("version")}, "stats": report["stats"],
       "suites": [s for s in report["suites"] if s.get("file") == "accessibility.e2e.ts"]}
trim(out)
json.dump(out, open(dst, "w"), indent=1)
PY
```

The download was 44,494,844 bytes; the cut wrote 61,351 bytes, and the format made them 73,884.
The checks, with what each printed:

```bash
jq '[.. | objects | select(has("tests") and has("file"))] | length' base-accessibility-report.json
# 30
jq '[.. | objects | select((.name? // "") | startswith("axe "))] | length' base-accessibility-report.json
# 60
jq -c '[.. | objects | select((.name? // "") | startswith("axe ")) | .body | @base64d | fromjson | .toolOptions.runOnly] | unique' base-accessibility-report.json
# [{"type":"tag","values":["wcag2a","wcag2aa","wcag21a","wcag21aa"]}]
jq '[.. | objects | select((.name? // "") | startswith("axe ")) | .body | @base64d | fromjson | .violations | length] | add' base-accessibility-report.json
# 0
jq -r '.. | objects | select(has("stdout")) | .stdout[]? | .text? // empty' base-accessibility-report.json | grep -c '^A11Y'
# 60
jq -r '.. | objects | select(has("stdout")) | .stdout[]? | .text? // empty' base-accessibility-report.json | grep '^A11Y' | grep -cv 'critical=0 serious=0 moderate=0 minor=0'
# 0
jq -c '.config, .stats' base-accessibility-report.json
# {"version":"1.64.1"}
# {"startTime":"2026-12-04T01:29:22.532Z","duration":894963.787109375,"expected":2714,"skipped":17,"unexpected":0,"flaky":0}
```

The `stats` are the whole lane's, as the cut keeps them; the `suites` hold the scan's file alone.

## Capture 3: `head-list.json` and `head-report.json`

Captured on 2026-12-06 from source commit `6c63cd5a52f92d8f15d14b8ae17f20b3d3d372ab`, with only the scan's lossless gzip attachment transport changed: the transport patch of "Rebuilding captures 3–5", after which `e2e/accessibility.e2e.ts` had SHA-256 `7202f210fb8346b40cbd05cb47d900ce2d84d0f23445397c621587b197527b52`.
No application source or gate was changed.
Captures 3–5 have a scratch directory `D` of their own, not that of captures 1 and 2: `/legion/scratch/tmp/infra7681-w8.knDziV`, created with `mktemp -d /legion/scratch/tmp/infra7681-w8.XXXXXX`.
Commands below ran from the source tree's `packages/dispatch`, unless a copy is named.
All durations in these captures are gVisor pod figures, not CI performance estimates.

The prerequisite build was `bun run build:contracts && bun run build:web`, with combined output in `$D/build.log`; it exited 0.
The list and browser commands were:

```bash
env TMPDIR=/legion/scratch/tmp PLAYWRIGHT_BROWSERS_PATH=/legion/scratch/cache/ms-playwright \
  PLAYWRIGHT_JSON_OUTPUT_NAME="$D/head-list.json" \
  bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 \
  --list --reporter=json --grep ' answers (has|hides|in state shortcuts-open) ' \
  e2e/accessibility.e2e.ts e2e/focus-not-obscured.e2e.ts
jq -e '[.. | objects | select(has("tests") and has("file"))] | length as $n |
  if $n == 4 then $n else error("expected four rows") end' "$D/head-list.json"
env TMPDIR=/legion/scratch/tmp DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
  PLAYWRIGHT_BROWSERS_PATH=/legion/scratch/cache/ms-playwright PLAYWRIGHT_JSON_OUTPUT_NAME="$D/head-report.json" \
  bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 \
  --grep ' answers (has|hides|in state shortcuts-open) ' --reporter=line,json --output="$D/head-output" \
  e2e/accessibility.e2e.ts e2e/focus-not-obscured.e2e.ts 2>&1 | tee "$D/head.log"
exit "${PIPESTATUS[0]}"
```

The list exited 0, printed `Total: 4 tests in 2 files`, and the jq assertion printed `4`.
The browser exited 1 with `1 failed`, `3 passed (1.6m)`.
The failed scan is retained: shortcuts-open has three serious nodes in each scheme, and no application fix was made.
The stored `$D/head-summary.json` records:

```text
accessibility.e2e.ts answers has no accessibility violation in light or dark
  passed 10252ms; light/dark critical=0 serious=0 moderate=0 minor=0 accepted=0
accessibility.e2e.ts answers in state shortcuts-open has no accessibility violation in light or dark
  failed 8525ms; light/dark critical=0 serious=3 moderate=0 minor=0 accepted=0
focus-not-obscured.e2e.ts answers hides no focused element under a fixed or sticky part
  passed 7632ms; presses=23 focused=22 stop=left the page covered=0 unseen=0
focus-not-obscured.e2e.ts answers in state shortcuts-open hides no focused element under a fixed or sticky part
  passed 9387ms; presses=2 focused=2 stop=came back covered=0 unseen=0
```

After the cut, this command exited 0 and printed exactly the four titles above:

```bash
jq -r '.. | objects | select(has("tests") and has("file")) |
  "\(.file) \(.title)"' e2e/__tests__/fixtures/accessibility-evidence/head-report.json
```

### Lossless runtime transport

The runtime attachment is `application/gzip`, named `axe <route-state> <scheme>.json.gz`.
It compresses the complete `JSON.stringify(results, null, 2)` result directly; no axe field is removed.
Before cutting the fixture, the historical cut (`bun "$D/capture-tools.ts" head`, "Cutting captures 3–5") extracted the actual `axe answers light.json.gz` attachment to `$D/full-axe.json.gz` and gunzipped it to `$D/full-axe.json`.
The stored `$D/roundtrip.json` reads `original=177044`, `compressed=12253`, `equal=true`, `originalSerializationEqual=true`.
The equality checks compare the raw bytes with `gunzipSync(gzipSync(raw))`, and with `Buffer.from(JSON.stringify(JSON.parse(raw.toString()), null, 2))`.
The full result has 26 passes and 38 inapplicable rules, and holds all ten fields: `testEngine`, `testRunner`, `testEnvironment`, `timestamp`, `url`, `toolOptions`, `inapplicable`, `passes`, `incomplete`, `violations`.

Runtime reports and the original complete axe bytes remain uncut in `D`.
Captures 1 and 2 were not replaced or modified.

## Capture 4: `retry-list.json` and `retry-report.json`

The throwaway tree `M` was `$D/copy`, archived from the same source commit, with the changed scanner copied in ("The throwaway copy of captures 4 and 5").
Its dependency links point at the installed workspace dependencies; its contracts dist and initial web dist were copied from the prerequisite build.
The retry used that identical web dist, with index SHA-256 `8f605447a48ab5226ba09fe2b76d5e22980992165340da34677a35c3192cafcb`.
Only the copy's scan planted this first statement in the test callback (the retry patch of "Rebuilding captures 3–5"):

```ts
if (route.name === "answers" && state === undefined && test.info().retry === 0) {
  throw new Error("planted retry");
}
```

The list and browser commands, from `$M/packages/dispatch`:

```bash
env TMPDIR=/legion/scratch/tmp PLAYWRIGHT_BROWSERS_PATH=/legion/scratch/cache/ms-playwright \
  PLAYWRIGHT_JSON_OUTPUT_NAME="$D/retry-list.json" \
  bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=1 \
  --list --reporter=json --grep ' answers has ' e2e/accessibility.e2e.ts
env TMPDIR=/legion/scratch/tmp DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
  PLAYWRIGHT_BROWSERS_PATH=/legion/scratch/cache/ms-playwright PLAYWRIGHT_JSON_OUTPUT_NAME="$D/retry-report.json" \
  bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=1 \
  --grep ' answers has ' --reporter=line,json --output="$D/retry-output" \
  e2e/accessibility.e2e.ts 2>&1 | tee "$D/retry.log"
exit "${PIPESTATUS[0]}"
```

The listing printed `Total: 1 test in 1 file`.
The browser exited 0 with `1 flaky`.
The stored `$D/retry-summary.json` records attempt 0 `failed`, 240 ms, and attempt 1 `passed`, 9193 ms.
Its light and dark A11Y lines both count zero at every impact.
The historical cut ran as `bun "$D/capture-tools.ts" retry`.
This read of the committed cut exited 0 and printed `2`:

```bash
jq '[.. | objects | select(has("results")) | .results | length] | max' \
  e2e/__tests__/fixtures/accessibility-evidence/retry-report.json
```

## Capture 5: `cover-list.json` and `cover-report.json`

Only the throwaway copy's `web/src/features/inbox/Inbox.tsx` plants the fault (the cover patch of "Rebuilding captures 3–5", which holds the focus row's assertion as well).
Immediately after `searchRef` is created, a `useEffect` appends `#planted-focus-cover` to `document.body`.
It sets `position: fixed`, `z-index: 60`, `background: rgb(0, 0, 0)`, and `pointer-events: none`.
Each animation frame sets its `left`, `top`, `width`, and `height` to the search input's current `getBoundingClientRect()` values.
The effect cancels the frame and removes its bar on unmount.
No copy of this fault was put in the shared source tree.

The copy's focus row asserts the planted overlap immediately after `openRouteState`, before `walkFocus`.
It locates `getByRole("searchbox", { name: "Search asks", exact: true })`, reads both boxes, and asserts nonempty search dimensions and equality of all four dimensions to within 0.01 px.
It also asserts computed fixed positioning, opaque black background, pointer-events none, and z-index 60.
Only after that assertion passes does it print `PLANTED-OVERLAP` and start the walk.

The listing command, from `$M/packages/dispatch`, was:

```bash
env TMPDIR=/legion/scratch/tmp PLAYWRIGHT_BROWSERS_PATH=/legion/scratch/cache/ms-playwright \
  PLAYWRIGHT_JSON_OUTPUT_NAME="$D/cover-list.json" \
  bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 \
  --list --reporter=json --grep ' inbox hides ' e2e/focus-not-obscured.e2e.ts
```

It exited 0 and printed `Total: 1 test in 1 file`.
After the retry finished using its unchanged web dist, the copy alone was rebuilt and run:

```bash
(bun run build:web 2>&1 | tee "$D/cover-build.log"; exit "${PIPESTATUS[0]}") &&
(env TMPDIR=/legion/scratch/tmp DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
  PLAYWRIGHT_BROWSERS_PATH=/legion/scratch/cache/ms-playwright PLAYWRIGHT_JSON_OUTPUT_NAME="$D/cover-report.json" \
  bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 \
  --grep ' inbox hides ' --reporter=line,json --output="$D/cover-output" \
  e2e/focus-not-obscured.e2e.ts 2>&1 | tee "$D/cover.log"; exit "${PIPESTATUS[0]}")
```

The copy's build exited 0.
The browser exited 1 with `1 failed`, at `inbox: focused elements wholly covered by fixed or sticky parts`.
The stored `$D/cover-summary.json` records a failed 12505 ms attempt and:

```text
PLANTED-OVERLAP {"exact":true,"fixed":true,"opaque":true,"pointerNone":true,"zIndex":"60"}
FOCUS-COVERED route=inbox state=settled element=<input> "Search asks" (input[aria-label="Search asks"]) parts=<div> (#planted-focus-cover)
FOCUS route=inbox state=settled presses=64 focused=63 stop=left the page covered=1 unseen=0
```

The historical cut, `bun "$D/capture-tools.ts" cover`, checked failed status, the overlap assertion, a nonzero covered count, and equality with the actual FOCUS-COVERED count before keeping the fixture.
This read exited 0 and printed `1`:

```bash
jq '[.. | objects | select(has("stdout")) | .stdout[]? | .text? // empty |
  select(startswith("FOCUS-COVERED route=inbox "))] | length' \
  e2e/__tests__/fixtures/accessibility-evidence/cover-report.json
```

## The throwaway copy of captures 4 and 5

From the source tree's repository root, the copy was created with:

```bash
mkdir "$D/copy"
git archive 6c63cd5a52f92d8f15d14b8ae17f20b3d3d372ab | tar -x -C "$D/copy"
cp packages/dispatch/e2e/accessibility.e2e.ts "$D/copy/packages/dispatch/e2e/accessibility.e2e.ts"
ln -s /legion/workspaces/cybermonklabs/legion/infra-7681/node_modules "$D/copy/node_modules"
cp -a packages/dispatch/node_modules "$D/copy/packages/dispatch/node_modules"
cp -a packages/dispatch/e2e/node_modules "$D/copy/packages/dispatch/e2e/node_modules"
cp -a packages/proof-editor/node_modules "$D/copy/packages/proof-editor/node_modules"
cp -a packages/contracts/node_modules "$D/copy/packages/contracts/node_modules"
cp -a packages/contracts/dist "$D/copy/packages/contracts/dist"
cp -a packages/dispatch/web/dist "$D/copy/packages/dispatch/web/dist"
```

The copied web source received the cover effect before the retry ran, but that source was not built until after the retry finished.
Thus the retry served the unchanged prerequisite build; only the subsequent cover run served the planted web fault.
The full throwaway source edits remain at `$D/copy/packages/dispatch/e2e/accessibility.e2e.ts`, `$D/copy/packages/dispatch/e2e/focus-not-obscured.e2e.ts`, and `$D/copy/packages/dispatch/web/src/features/inbox/Inbox.tsx`.
Against the source commit they differ by exactly the three patches of "Rebuilding captures 3–5".

## Cutting captures 3–5

The historical cut was `bun "$D/capture-tools.ts" head`, `retry` or `cover`: a script kept in `D` alone, never in this repository, which read `$D/<mode>-report.json` and `$D/<mode>-list.json` and wrote the cut pair into this directory.
`cut-captures.ts` below is its portable equivalent: the same checks of each capture and the same cut, with the raw directory and the output directory as its arguments.
Run over the six raw reports and lists stored in `D`, it writes six files byte-for-byte equal to the six committed here.

```bash
cat > "$D/cut-captures.ts" <<'TS'
// Cuts a raw capture of the accessibility evidence into its two committed fixture files.
// Usage: bun cut-captures.ts <head|retry|cover> <raw-dir> <fixture-dir>
// Reads <raw-dir>/<mode>-report.json and <raw-dir>/<mode>-list.json, refuses a capture that does
// not hold what its section records, and writes <fixture-dir>/<mode>-list.json and
// <fixture-dir>/<mode>-report.json.
import { readFileSync, writeFileSync } from "node:fs";
import { gunzipSync, gzipSync } from "node:zlib";

interface Attachment {
  name: string;
  contentType: string;
  body?: string;
}
interface Attempt {
  status: string;
  stdout?: { text?: string }[];
  attachments?: Attachment[];
}
interface Spec {
  file: string;
  tests?: { results: Attempt[] }[];
}
interface Suite {
  file?: string;
  specs?: Spec[];
  suites?: Suite[];
}

const [mode, raw, out] = process.argv.slice(2);
if (!["head", "retry", "cover"].includes(mode ?? "") || !raw || !out) {
  throw new Error("usage: bun cut-captures.ts <head|retry|cover> <raw-dir> <fixture-dir>");
}
const report = JSON.parse(readFileSync(`${raw}/${mode}-report.json`, "utf8"));
const list = JSON.parse(readFileSync(`${raw}/${mode}-list.json`, "utf8"));
const specs = (node: Suite): Spec[] => [
  ...(node.specs ?? []),
  ...(node.suites ?? []).flatMap(specs),
];
const rows = specs(report).flatMap((spec) => (spec.tests ?? []).map((test) => test.results));
const lines = rows
  .flat()
  .flatMap((attempt) => attempt.stdout ?? [])
  .flatMap((chunk) => (chunk.text ?? "").split("\n"));

if (mode === "head") {
  if (rows.length !== 4 || specs(list).length !== 4) throw new Error("expected four rows");
  // The runtime attachment is the complete axe result: gunzip gives back the serializer's bytes.
  const attachment = rows
    .flat()
    .flatMap((attempt) => attempt.attachments ?? [])
    .find((candidate) => candidate.name.startsWith("axe "));
  if (attachment?.body === undefined) throw new Error("missing full axe attachment");
  const compressed = Buffer.from(attachment.body, "base64");
  const original = gunzipSync(compressed);
  const parsed = JSON.parse(original.toString());
  const roundtrip = {
    name: attachment.name,
    original: original.length,
    compressed: compressed.length,
    equal: original.equals(gunzipSync(gzipSync(original))),
    originalSerializationEqual: original.equals(Buffer.from(JSON.stringify(parsed, null, 2))),
    fields: Object.keys(parsed),
    passes: parsed.passes.length,
    inapplicable: parsed.inapplicable.length,
  };
  if (!roundtrip.equal || !roundtrip.originalSerializationEqual) {
    throw new Error("lossy axe transport");
  }
  console.log(JSON.stringify(roundtrip));
}
if (mode === "retry") {
  const statuses = rows.map((results) => results.map((attempt) => attempt.status).join(","));
  if (statuses.join(";") !== "failed,passed") throw new Error("retry capture must fail then pass");
}
if (mode === "cover") {
  const covers = lines.filter((line) => line.startsWith("FOCUS-COVERED route=inbox "));
  const focus = lines.find((line) => line.startsWith("FOCUS route=inbox "));
  const covered = Number(focus?.match(/ covered=(\d+)/)?.[1]);
  if (
    rows.length !== 1 ||
    rows[0]?.at(-1)?.status !== "failed" ||
    !(covered >= 1) ||
    covers.length !== covered ||
    !lines.some((line) => line.startsWith("PLANTED-OVERLAP "))
  ) {
    throw new Error(`invalid cover capture: covered=${covered}, lines=${covers.length}`);
  }
}

// The axe-name/body filter: only an `axe …` attachment that carries its body inline is cut. A
// `trace` or `error-context` attachment names a file (`path`) and has no body, and is kept as is.
const trim = (node: unknown): void => {
  if (node === null || typeof node !== "object") return;
  const attachment = node as Partial<Attachment>;
  if (
    typeof attachment.name === "string" &&
    attachment.name.startsWith("axe ") &&
    typeof attachment.body === "string" &&
    typeof attachment.contentType === "string"
  ) {
    const gzip = attachment.contentType === "application/gzip";
    const bytes = Buffer.from(attachment.body, "base64");
    const axe = JSON.parse((gzip ? gunzipSync(bytes) : bytes).toString());
    const cut = Buffer.from(
      JSON.stringify({
        testEngine: axe.testEngine,
        toolOptions: axe.toolOptions,
        violations: axe.violations,
        incomplete: [],
        passes: [],
        inapplicable: [],
      })
    );
    attachment.body = (gzip ? gzipSync(cut) : cut).toString("base64");
  }
  for (const value of Object.values(node)) trim(value);
};

const cut = {
  config: { version: report.config.version },
  stats: report.stats,
  suites: report.suites.filter((suite: Suite) =>
    ["accessibility.e2e.ts", "focus-not-obscured.e2e.ts"].includes(suite.file ?? "")
  ),
};
trim(cut);
const selection = { config: { version: list.config.version }, suites: list.suites };
writeFileSync(`${out}/${mode}-list.json`, `${JSON.stringify(selection, null, 2)}\n`);
writeFileSync(`${out}/${mode}-report.json`, `${JSON.stringify(cut, null, 2)}\n`);
TS
```

From `packages/dispatch`, with the raw files in `D`, this writes the six fixture files; `head` also prints the transport round trip it checked, as `$D/roundtrip.json` holds it:

```bash
for mode in head retry cover; do
  bun "$D/cut-captures.ts" "$mode" "$D" e2e/__tests__/fixtures/accessibility-evidence || exit 1
done
```

The cut follows capture 2's: of each `axe …` attachment that carries its body inline, it keeps `testEngine`, `toolOptions` and `violations`, and sets `incomplete`, `passes` and `inapplicable` to empty arrays.
A gzip attachment is decoded from base64, gunzipped, cut, gzipped again and encoded in base64 again.
The containing report is cut to `{ config: { version }, stats, suites }`, with suites filtered to `accessibility.e2e.ts` and `focus-not-obscured.e2e.ts`; it keeps report stats, attempt durations, stdout, failures and the other attachments.
`JSON.stringify(value, null, 2) + "\n"` writes each report and each list's `{ config: { version }, suites }`, so a list keeps its real suites and `config.version`.
The original report's failures and their paths are evidence and are not rewritten.
All new captures were taken before the reader implementation was written.

## Rebuilding captures 3–5

A rebuild is a new run: its durations, scratch paths and, where the application has changed, its findings are its own, and only the raw files stored in `D` reproduce the committed bytes.
It needs a clone that holds the source commit, `patch`, and the tools `e2e/README.md` names for a browser run.
Set `DISPATCH_E2E_PG_BIN` to a PostgreSQL installation's `bin` directory, and `PLAYWRIGHT_BROWSERS_PATH` where Playwright's browsers are not in its default place.
From the clone's root, the copy and its three patches:

```bash
D=$(mktemp -d "${TMPDIR:-/tmp}/accessibility-captures.XXXXXX")
M="$D/copy"
mkdir "$M"
git archive 6c63cd5a52f92d8f15d14b8ae17f20b3d3d372ab | tar -x -C "$M"
cat > "$D/transport.patch" <<'PATCH'
--- a/packages/dispatch/e2e/accessibility.e2e.ts
+++ b/packages/dispatch/e2e/accessibility.e2e.ts
@@ -15,6 +15,8 @@
  *  @stack real three of its scanned routes wait on the live document's connected status, which the
  *  Yjs socket alone gives, and its review states open live writes and server-computed state
  *  through `openRouteState` */
+import { gzipSync } from "node:zlib";
+
 import AxeBuilder from "@axe-core/playwright";
 
 import { accessibilityExclusions } from "./accessibility-exclusions";
@@ -242,9 +244,9 @@
         await page.emulateMedia({ colorScheme });
         await holdRouteState(page, item, seed, { reopen: colorScheme === "dark" });
         const results = await new AxeBuilder({ page }).withTags(AXE_TAGS).analyze();
-        await testInfo.attach(`axe ${key} ${colorScheme}.json`, {
-          body: JSON.stringify(results, null, 2),
-          contentType: "application/json",
+        await testInfo.attach(`axe ${key} ${colorScheme}.json.gz`, {
+          body: gzipSync(JSON.stringify(results, null, 2)),
+          contentType: "application/gzip",
         });
 
         const judged = judgeAxe(results, key, accessibilityExclusions);
PATCH
cat > "$D/retry.patch" <<'PATCH'
--- a/packages/dispatch/e2e/accessibility.e2e.ts
+++ b/packages/dispatch/e2e/accessibility.e2e.ts
@@ -235,6 +235,9 @@
   // SLOW(>=2s): a database reset, the review corpus, a sign-in, opening the route state and two
   // axe scans of a drawn page.
   test(title, async ({ browser }, testInfo) => {
+    if (route.name === "answers" && state === undefined && test.info().retry === 0) {
+      throw new Error("planted retry");
+    }
     // The seed's waits give up at the bound this row's own assertions use, inside the row's clock.
     const seed = await seedReviewRoutes({ boundMs: expectTimeout });
     await withAlice(browser, async (page) => {
PATCH
cat > "$D/cover.patch" <<'PATCH'
--- a/packages/dispatch/web/src/features/inbox/Inbox.tsx
+++ b/packages/dispatch/web/src/features/inbox/Inbox.tsx
@@ -1289,6 +1289,35 @@
   };
   /** The search box, so `f` can land the reader's focus in it from anywhere on the page. */
   const searchRef = useRef<HTMLInputElement>(null);
+  useEffect(() => {
+    const bar = document.createElement("div");
+    bar.id = "planted-focus-cover";
+    Object.assign(bar.style, {
+      position: "fixed",
+      zIndex: "60",
+      background: "rgb(0, 0, 0)",
+      pointerEvents: "none",
+    });
+    document.body.append(bar);
+    let frame = 0;
+    const place = () => {
+      const box = searchRef.current?.getBoundingClientRect();
+      if (box) {
+        Object.assign(bar.style, {
+          left: `${box.left}px`,
+          top: `${box.top}px`,
+          width: `${box.width}px`,
+          height: `${box.height}px`,
+        });
+      }
+      frame = requestAnimationFrame(place);
+    };
+    frame = requestAnimationFrame(place);
+    return () => {
+      cancelAnimationFrame(frame);
+      bar.remove();
+    };
+  }, []);
   // What the box narrows by: the address's text, cut as the box itself cuts what it writes, and
   // split into words once per render rather than once per row. An address that arrived with a
   // longer `?q=` is left as it is: the list is filtered by the cut text, while the box shows
--- a/packages/dispatch/e2e/focus-not-obscured.e2e.ts
+++ b/packages/dispatch/e2e/focus-not-obscured.e2e.ts
@@ -42,6 +42,24 @@
     const seed = await seedReviewRoutes({ boundMs: expectTimeout });
     await withAlice(browser, async (page) => {
       await openRouteState(page, item, seed);
+      const overlap = await page.getByRole("searchbox", { name: "Search asks", exact: true }).evaluate((search) => {
+        const bar = document.getElementById("planted-focus-cover");
+        if (!bar) throw new Error("missing planted cover");
+        const box = search.getBoundingClientRect();
+        const cover = bar.getBoundingClientRect();
+        const style = getComputedStyle(bar);
+        return {
+          exact: box.width > 0 && box.height > 0 && ["left", "top", "width", "height"].every(
+            (key) => Math.abs(box[key as "left" | "top" | "width" | "height"] - cover[key as "left" | "top" | "width" | "height"]) < 0.01
+          ),
+          fixed: style.position === "fixed",
+          opaque: style.backgroundColor === "rgb(0, 0, 0)",
+          pointerNone: style.pointerEvents === "none",
+          zIndex: style.zIndex,
+        };
+      });
+      expect(overlap).toEqual({ exact: true, fixed: true, opaque: true, pointerNone: true, zIndex: "60" });
+      console.log(`PLANTED-OVERLAP ${JSON.stringify(overlap)}`);
       const witness = state?.opened(page);
       const result = await walkFocus(page, {
         bound: FOCUS_BOUND,
PATCH
patch -p1 -d "$M" < "$D/transport.patch"
cd "$M" && bun install --frozen-lockfile
cd "$M/packages/dispatch" && bun run build:contracts && bun run build:web
```

Capture 3, on that build, from `$M/packages/dispatch`; the run exits 1 for its failed shortcuts-open scan:

```bash
PLAYWRIGHT_JSON_OUTPUT_NAME="$D/head-list.json" bunx playwright test --config e2e/playwright.config.ts \
  --project=chromium --workers=1 --retries=0 --list --reporter=json \
  --grep ' answers (has|hides|in state shortcuts-open) ' e2e/accessibility.e2e.ts e2e/focus-not-obscured.e2e.ts
PLAYWRIGHT_JSON_OUTPUT_NAME="$D/head-report.json" bunx playwright test --config e2e/playwright.config.ts \
  --project=chromium --workers=1 --retries=0 --grep ' answers (has|hides|in state shortcuts-open) ' \
  --reporter=line,json --output="$D/head-output" e2e/accessibility.e2e.ts e2e/focus-not-obscured.e2e.ts
```

Capture 4, the retry plant on the same build; the run exits 0 with one flaky row:

```bash
patch -p1 -d "$M" < "$D/retry.patch"
PLAYWRIGHT_JSON_OUTPUT_NAME="$D/retry-list.json" bunx playwright test --config e2e/playwright.config.ts \
  --project=chromium --workers=1 --retries=1 --list --reporter=json --grep ' answers has ' \
  e2e/accessibility.e2e.ts
PLAYWRIGHT_JSON_OUTPUT_NAME="$D/retry-report.json" bunx playwright test --config e2e/playwright.config.ts \
  --project=chromium --workers=1 --retries=1 --grep ' answers has ' --reporter=line,json \
  --output="$D/retry-output" e2e/accessibility.e2e.ts
```

Capture 5, the cover plant and its focus-row assertion, served by a new web build; the run exits 1 for its covered search box:

```bash
patch -p1 -d "$M" < "$D/cover.patch"
bun run build:web
PLAYWRIGHT_JSON_OUTPUT_NAME="$D/cover-list.json" bunx playwright test --config e2e/playwright.config.ts \
  --project=chromium --workers=1 --retries=0 --list --reporter=json --grep ' inbox hides ' \
  e2e/focus-not-obscured.e2e.ts
PLAYWRIGHT_JSON_OUTPUT_NAME="$D/cover-report.json" bunx playwright test --config e2e/playwright.config.ts \
  --project=chromium --workers=1 --retries=0 --grep ' inbox hides ' --reporter=line,json \
  --output="$D/cover-output" e2e/focus-not-obscured.e2e.ts
```

Then, with `cut-captures.ts` written into `$D` as "Cutting captures 3–5" gives it, the cuts of the new run, which refuse a capture that does not hold what its section records:

```bash
mkdir "$D/cut"
for mode in head retry cover; do bun "$D/cut-captures.ts" "$mode" "$D" "$D/cut" || exit 1; done
```

## Reading the evidence

From `packages/dispatch`:

```bash
bun e2e/tools/accessibility-evidence.ts --base \
  --report e2e/__tests__/fixtures/accessibility-evidence/base-accessibility-report.json
bun e2e/tools/accessibility-evidence.ts \
  --list e2e/__tests__/fixtures/accessibility-evidence/head-list.json \
  --report e2e/__tests__/fixtures/accessibility-evidence/head-report.json
```

For separately captured focus rows, add `--focus-list <list.json> --focus-report <report.json>`.
The CLI prints JSON with the mode, route-state set and count, exclusion count, printed and recomputed impact totals, per-scheme scan evidence, focus measurements, file row-seconds, and inconsistencies.
It validates the final attempt's evidence against its own row identity and the list; all non-skipped attempts still contribute to time.
Base mode reads the original titles and A11Y lines and imposes no head tag, list, or focus contract.
Head mode requires exactly the five tags of `REQUIRED_AXE_TAGS` (WCAG 2.0, 2.1 and 2.2, levels A and AA), tag selection, no rules override, matching node counts, and scan/focus state equality when focus inputs are present.
Empty rows or lines produce `UNKNOWN` and exit 1; an empty exclusion array produces the known count 0.
A nonempty inconsistent reading is `INVALID` and exits 1.
Malformed JSON, base64, or gzip cannot become an empty successful scan.
`KNOWN` means the evidence agrees, not that the application passes accessibility: the retained scan's six serious nodes and the negative control's covered search box remain visible with their failed browser statuses.

The permanent tests use the real retry and cover captures, vary the captured identities and payloads in memory, and exercise the CLI through bounded subprocesses.
No test reads source wording or depends on incidental output formatting.

Capture 3 found `color-contrast (serious)` on three nodes of the shortcuts dialog in each scheme.
The gate reported all six; these pre-fix application violations were left unchanged.

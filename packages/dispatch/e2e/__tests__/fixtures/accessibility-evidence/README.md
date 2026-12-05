# Accessibility evidence, captured from real runs

Each file here is the output of a real run, cut with the command beside it.
They are for the tests of the scan's gate (`e2e/__tests__/accessibility-gate.test.ts`, INFRA-7681's plan W3) and of the evidence reader (`e2e/__tests__/accessibility-evidence.test.ts`, W8), which read these files and never a result written by hand (W0).

Both files were captured for INFRA-7681 on 2026-12-04, at main `6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1`.
Below, `D` is a scratch directory made with `mktemp -d "$TMPDIR/infra7681-w0-d.XXXXXX"`, and `M` is a copy of that main made with `mktemp -d "$TMPDIR/infra7681-w0-main.XXXXXX"`.
Each cut ran in this directory.
In the shell that ran them, `jq` was a built-in jaq 3.1.1; `/usr/bin/jq` (jq-1.7) gives the same bytes for the cut of capture 1, and every check below ran with `/usr/bin/jq`.

Each file was then formatted with `bunx biome format --write axe-issue-artifact-light.json base-accessibility-report.json`, since `bunx biome check e2e` checks the format of the JSON files here too.
The format changes no value: `jq -S .` of each file is the same before and after it.

The head run of the new rows, the planted retry and the planted cover (the plan's captures 3 to 5) are captured once the rows and the reader they feed exist, and are added here then.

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

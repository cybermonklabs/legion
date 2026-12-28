## Reproduce the graph counts

Use two clean checkouts: base `6ac1341446a047250606ddaf6729e42c0ccca2f7` and this pull request's head. The intersection uses **only** the 344 unique cacheable labels between `-- run, cacheable` and `-- run, external` in `main-after-e02.count.txt` (the `model.go` edit, identical to its revert), from replay Job `reach-after-20261222t205855z-m8ntl` at `ccd91893fa34555c182f7d76a900ce083359971d`. The exact extracted labels are in the cohort section below.

```sh
scratch=$(mktemp -d)
# Set base_checkout and head_checkout to the two absolute checkout paths.
for arm in base head; do
  case "$arm" in base) checkout=$base_checkout;; head) checkout=$head_checkout;; esac
  (cd "$checkout" && bazel query --noimplicit_deps --order_output=no --output=xml \
    'kind(rule, //...) + //packages/envoy/internal/dispatch/model:model.go') > "$scratch/$arm.xml"
done
gh pr view 12475 --repo cybermonklabs/legion --json body --jq .body > "$scratch/review.md"
python3 - "$scratch" <<'PY'
from collections import defaultdict
from pathlib import Path
import sys
import xml.etree.ElementTree as ET
root = Path(sys.argv[1])
body = (root / 'review.md').read_text()
cohort = set(body.split('<!-- model-reach-cohort-begin -->\n```text\n', 1)[1].split('\n```', 1)[0].splitlines())
assert len(cohort) == 344
pkg = '//packages/envoy/internal/dispatch/model:'
results = {}
for arm in ('base', 'head'):
    nodes = {n.get('name'): n for n in ET.parse(root / f'{arm}.xml').getroot()}
    reverse = defaultdict(set)
    for parent, node in nodes.items():
        for entry in node.findall('rule-input'):
            child = entry.get('name')
            if child in nodes:
                reverse[child].add(parent)
    for what, child in [('file', pkg+'model.go'), ('library', pkg+'model')]:
        assert child in nodes
        frontier = [child]
        seen = {child}
        for node in frontier:
            more = reverse[node] - seen
            seen.update(more)
            frontier.extend(sorted(more))
        results[arm, what] = seen & cohort
        print(arm, what, len(results[arm, what]))
assert not (results['head', 'file'] - results['base', 'file'])
print('\n'.join(sorted(results['base', 'file'] - results['head', 'file'])))
PY
```

set -uo pipefail
out=/work/out; mkdir -p "$out"
echo "$(date -u +%FT%TZ) head=$(git rev-parse HEAD)" | tee -a "$out/status.txt"
bun install --frozen-lockfile --ignore-scripts > "$out/install.log" 2>&1; echo "install exit $?" | tee -a "$out/status.txt"
echo 'WwogWwogICJ0b3AiLAogICIgICAgY29kZVxuLSAtXG5cbiAgdGV4dFxuIgogXSwKIFsKICAidG9wLW9yZGVyZWQtaW5uZXIiLAogICIgICAgY29kZVxuLSAyLlxuXG4gIHRleHRcbiIKIF0sCiBbCiAgInF1b3RlIiwKICAiPiAgICAgY29kZVxuPiAtIC1cbj5cbj4gICB0ZXh0XG4iCiBdLAogWwogICJidWxsZXQtaXRlbSIsCiAgIi0gYVxuXG4gICAgICBjb2RlXG4gIC0gLVxuXG4gICAgdGV4dFxuIgogXSwKIFsKICAib3JkZXJlZC1pdGVtIiwKICAiMS4gYVxuXG4gICAgICAgY29kZVxuICAgLSAtXG5cbiAgICAgdGV4dFxuIgogXSwKIFsKICAib3JkZXJlZC1pdGVtLXF1b3RlIiwKICAiMS4gYVxuXG4gICAgICAgY29kZVxuICAgPiAtIC1cbiAgID5cbiAgID4gICB0ZXh0XG4iCiBdLAogWwogICJmb290bm90ZSIsCiAgInhbXmZdXG5cblteZl06IGFcblxuICAgICAgICBjb2RlXG4gICAgLSAtXG5cbiAgICAgIHRleHRcbiIKIF0sCiBbCiAgInR5cGVkIiwKICAiOjo6Y2FsbG91dHtraW5kPVwibm90ZVwiIHRpdGxlPVwiVFwifVxuICAgIGNvZGVcbi0gLVxuXG4gIHRleHRcbjo6OlxuIgogXSwKIFsKICAidHlwZWQtaW4tcXVvdGUiLAogICI+IDo6OmNhbGxvdXR7a2luZD1cIm5vdGVcIiB0aXRsZT1cIlRcIn1cbj4gICAgIGNvZGVcbj4gLSAtXG4+XG4+ICAgdGV4dFxuPiA6OjpcbiIKIF0sCiBbCiAgInVwc3RyZWFtLTIiLAogICIgICAgY29kZVxuXG4yLiB3b3JkXG4iCiBdLAogWwogICJ1cHN0cmVhbS1ibGFuayIsCiAgIiAgICBjb2RlXG4tXG4gIHdvcmRcbiIKIF0sCiBbCiAgInRvcC1ub2NvZGUiLAogICItIC1cblxuICB0ZXh0XG4iCiBdLAogWwogICJ0b3Atb3JkZXJlZC1pbm5lci1ub2NvZGUiLAogICItIDIuXG5cbiAgdGV4dFxuIgogXSwKIFsKICAicXVvdGUtbm9jb2RlIiwKICAiPiAtIC1cbj5cbj4gICB0ZXh0XG4iCiBdLAogWwogICJidWxsZXQtaXRlbS1ub2NvZGUiLAogICItIGFcblxuICAtIC1cblxuICAgIHRleHRcbiIKIF0sCiBbCiAgIm9yZGVyZWQtaXRlbS1ub2NvZGUiLAogICIxLiBhXG5cbiAgIC0gLVxuXG4gICAgIHRleHRcbiIKIF0sCiBbCiAgImZvb3Rub3RlLW5vY29kZSIsCiAgInhbXmZdXG5cblteZl06IGFcblxuICAgIC0gLVxuXG4gICAgICB0ZXh0XG4iCiBdLAogWwogICJ0eXBlZC1ub2NvZGUiLAogICI6OjpjYWxsb3V0e2tpbmQ9XCJub3RlXCIgdGl0bGU9XCJUXCJ9XG4tIC1cblxuICB0ZXh0XG46OjpcbiIKIF0sCiBbCiAgInR5cGVkLWluLXF1b3RlLW5vY29kZSIsCiAgIj4gOjo6Y2FsbG91dHtraW5kPVwibm90ZVwiIHRpdGxlPVwiVFwifVxuPiAtIC1cbj5cbj4gICB0ZXh0XG4+IDo6OlxuIgogXSwKIFsKICAid3JpdHRlbi13aXRoLWJsYW5rLWFmdGVyLWZlbmNlIiwKICAiYGBgXG5jb2RlXG5gYGBcblxuKlxuICAqXG5cbiAgdGV4dFxuIgogXSwKIFsKICAid3JpdHRlbi13aXRoLWJsYW5rIiwKICAiKlxuICAqXG5cbiAgdGV4dFxuIgogXSwKIFsKICAidGlnaHQtdG9wIiwKICAiYGBgXG5jb2RlXG5gYGBcblxuKlxuICAqXG4gIHRleHRcbiIKIF0sCiBbCiAgImJsYW5rLXRvcCIsCiAgImBgYFxuY29kZVxuYGBgXG5cbipcbiAgKlxuXG4gIHRleHRcbiIKIF0sCiBbCiAgInRpZ2h0LW5vZmVuY2UtdG9wIiwKICAiKlxuICAqXG4gIHRleHRcbiIKIF0sCiBbCiAgImJsYW5rLW5vZmVuY2UtdG9wIiwKICAiKlxuICAqXG5cbiAgdGV4dFxuIgogXSwKIFsKICAidGlnaHQtdG9wLW9yZGVyZWQtaW5uZXIiLAogICJgYGBcbmNvZGVcbmBgYFxuXG4qXG4gIDIuXG4gIHRleHRcbiIKIF0sCiBbCiAgImJsYW5rLXRvcC1vcmRlcmVkLWlubmVyIiwKICAiYGBgXG5jb2RlXG5gYGBcblxuKlxuICAyLlxuXG4gIHRleHRcbiIKIF0sCiBbCiAgInRpZ2h0LW5vZmVuY2UtdG9wLW9yZGVyZWQtaW5uZXIiLAogICIqXG4gIDIuXG4gIHRleHRcbiIKIF0sCiBbCiAgImJsYW5rLW5vZmVuY2UtdG9wLW9yZGVyZWQtaW5uZXIiLAogICIqXG4gIDIuXG5cbiAgdGV4dFxuIgogXSwKIFsKICAidGlnaHQtcXVvdGUiLAogICI+IGBgYFxuPiBjb2RlXG4+IGBgYFxuPlxuPiAqXG4+ICAgKlxuPiAgIHRleHRcbiIKIF0sCiBbCiAgImJsYW5rLXF1b3RlIiwKICAiPiBgYGBcbj4gY29kZVxuPiBgYGBcbj5cbj4gKlxuPiAgICpcbj5cbj4gICB0ZXh0XG4iCiBdLAogWwogICJ0aWdodC1ub2ZlbmNlLXF1b3RlIiwKICAiPiAqXG4+ICAgKlxuPiAgIHRleHRcbiIKIF0sCiBbCiAgImJsYW5rLW5vZmVuY2UtcXVvdGUiLAogICI+ICpcbj4gICAqXG4+XG4+ICAgdGV4dFxuIgogXSwKIFsKICAidGlnaHQtYnVsbGV0LWl0ZW0iLAogICIqIGFcblxuICBgYGBcbiAgY29kZVxuICBgYGBcblxuICAqXG4gICAgKlxuICAgIHRleHRcbiIKIF0sCiBbCiAgImJsYW5rLWJ1bGxldC1pdGVtIiwKICAiKiBhXG5cbiAgYGBgXG4gIGNvZGVcbiAgYGBgXG5cbiAgKlxuICAgICpcblxuICAgIHRleHRcbiIKIF0sCiBbCiAgInRpZ2h0LW5vZmVuY2UtYnVsbGV0LWl0ZW0iLAogICIqIGFcblxuICAqXG4gICAgKlxuICAgIHRleHRcbiIKIF0sCiBbCiAgImJsYW5rLW5vZmVuY2UtYnVsbGV0LWl0ZW0iLAogICIqIGFcblxuICAqXG4gICAgKlxuXG4gICAgdGV4dFxuIgogXSwKIFsKICAidGlnaHQtb3JkZXJlZC1pdGVtIiwKICAiMS4gYVxuXG4gICBgYGBcbiAgIGNvZGVcbiAgIGBgYFxuXG4gICAqXG4gICAgICpcbiAgICAgdGV4dFxuIgogXSwKIFsKICAiYmxhbmstb3JkZXJlZC1pdGVtIiwKICAiMS4gYVxuXG4gICBgYGBcbiAgIGNvZGVcbiAgIGBgYFxuXG4gICAqXG4gICAgICpcblxuICAgICB0ZXh0XG4iCiBdLAogWwogICJ0aWdodC1ub2ZlbmNlLW9yZGVyZWQtaXRlbSIsCiAgIjEuIGFcblxuICAgKlxuICAgICAqXG4gICAgIHRleHRcbiIKIF0sCiBbCiAgImJsYW5rLW5vZmVuY2Utb3JkZXJlZC1pdGVtIiwKICAiMS4gYVxuXG4gICAqXG4gICAgICpcblxuICAgICB0ZXh0XG4iCiBdLAogWwogICJ0aWdodC1vcmRlcmVkLWl0ZW0tcXVvdGUiLAogICIxLiBhXG5cbiAgIGBgYFxuICAgY29kZVxuICAgYGBgXG5cbiAgID4gKlxuICAgPiAgICpcbiAgID4gICB0ZXh0XG4iCiBdLAogWwogICJibGFuay1vcmRlcmVkLWl0ZW0tcXVvdGUiLAogICIxLiBhXG5cbiAgIGBgYFxuICAgY29kZVxuICAgYGBgXG5cbiAgID4gKlxuICAgPiAgICpcbiAgID5cbiAgID4gICB0ZXh0XG4iCiBdLAogWwogICJ0aWdodC1ub2ZlbmNlLW9yZGVyZWQtaXRlbS1xdW90ZSIsCiAgIjEuIGFcblxuICAgPiAqXG4gICA+ICAgKlxuICAgPiAgIHRleHRcbiIKIF0sCiBbCiAgImJsYW5rLW5vZmVuY2Utb3JkZXJlZC1pdGVtLXF1b3RlIiwKICAiMS4gYVxuXG4gICA+ICpcbiAgID4gICAqXG4gICA+XG4gICA+ICAgdGV4dFxuIgogXSwKIFsKICAidGlnaHQtZm9vdG5vdGUiLAogICJ4W15mXVxuXG5bXmZdOiBhXG5cbiAgICBgYGBcbiAgICBjb2RlXG4gICAgYGBgXG5cbiAgICAqXG4gICAgICAqXG4gICAgICB0ZXh0XG4iCiBdLAogWwogICJibGFuay1mb290bm90ZSIsCiAgInhbXmZdXG5cblteZl06IGFcblxuICAgIGBgYFxuICAgIGNvZGVcbiAgICBgYGBcblxuICAgICpcbiAgICAgICpcblxuICAgICAgdGV4dFxuIgogXSwKIFsKICAidGlnaHQtbm9mZW5jZS1mb290bm90ZSIsCiAgInhbXmZdXG5cblteZl06IGFcblxuICAgICpcbiAgICAgICpcbiAgICAgIHRleHRcbiIKIF0sCiBbCiAgImJsYW5rLW5vZmVuY2UtZm9vdG5vdGUiLAogICJ4W15mXVxuXG5bXmZdOiBhXG5cbiAgICAqXG4gICAgICAqXG5cbiAgICAgIHRleHRcbiIKIF0sCiBbCiAgInRpZ2h0LXR5cGVkIiwKICAiOjo6Y2FsbG91dHtraW5kPVwibm90ZVwiIHRpdGxlPVwiVFwifVxuYGBgXG5jb2RlXG5gYGBcblxuKlxuICAqXG4gIHRleHRcbjo6OlxuIgogXSwKIFsKICAiYmxhbmstdHlwZWQiLAogICI6OjpjYWxsb3V0e2tpbmQ9XCJub3RlXCIgdGl0bGU9XCJUXCJ9XG5gYGBcbmNvZGVcbmBgYFxuXG4qXG4gICpcblxuICB0ZXh0XG46OjpcbiIKIF0sCiBbCiAgInRpZ2h0LW5vZmVuY2UtdHlwZWQiLAogICI6OjpjYWxsb3V0e2tpbmQ9XCJub3RlXCIgdGl0bGU9XCJUXCJ9XG4qXG4gICpcbiAgdGV4dFxuOjo6XG4iCiBdLAogWwogICJibGFuay1ub2ZlbmNlLXR5cGVkIiwKICAiOjo6Y2FsbG91dHtraW5kPVwibm90ZVwiIHRpdGxlPVwiVFwifVxuKlxuICAqXG5cbiAgdGV4dFxuOjo6XG4iCiBdLAogWwogICJ0aWdodC10eXBlZC1pbi1xdW90ZSIsCiAgIj4gOjo6Y2FsbG91dHtraW5kPVwibm90ZVwiIHRpdGxlPVwiVFwifVxuPiBgYGBcbj4gY29kZVxuPiBgYGBcbj5cbj4gKlxuPiAgICpcbj4gICB0ZXh0XG4+IDo6OlxuIgogXSwKIFsKICAiYmxhbmstdHlwZWQtaW4tcXVvdGUiLAogICI+IDo6OmNhbGxvdXR7a2luZD1cIm5vdGVcIiB0aXRsZT1cIlRcIn1cbj4gYGBgXG4+IGNvZGVcbj4gYGBgXG4+XG4+ICpcbj4gICAqXG4+XG4+ICAgdGV4dFxuPiA6OjpcbiIKIF0sCiBbCiAgInRpZ2h0LW5vZmVuY2UtdHlwZWQtaW4tcXVvdGUiLAogICI+IDo6OmNhbGxvdXR7a2luZD1cIm5vdGVcIiB0aXRsZT1cIlRcIn1cbj4gKlxuPiAgICpcbj4gICB0ZXh0XG4+IDo6OlxuIgogXSwKIFsKICAiYmxhbmstbm9mZW5jZS10eXBlZC1pbi1xdW90ZSIsCiAgIj4gOjo6Y2FsbG91dHtraW5kPVwibm90ZVwiIHRpdGxlPVwiVFwifVxuPiAqXG4+ICAgKlxuPlxuPiAgIHRleHRcbj4gOjo6XG4iCiBdLAogWwogICJjb2RlLXF1b3RlLW9wZW5lZC1lYXJsaWVyIiwKICAiICAgIGNvZGVcbj5cbj4gLSAtXG4+XG4+ICAgdGV4dFxuIgogXSwKIFsKICAib3JkZXJlZC1pdGVtLXF1b3RlLW5vY29kZSIsCiAgIjEuIGFcblxuICAgPiAtIC1cbiAgID5cbiAgID4gICB0ZXh0XG4iCiBdCl0=' | base64 -d > /work/tmp/zz-texts.json
cat > /work/tmp/zz-client-probe.sh <<'ZZEOF'
# LINUX-3830's client spelling probe (not for merge), run from a repository root at any ref that
# holds packages/envoy/internal/dispatch/docs (ReplacementRendering, SeedRendering) and
# packages/envoy-client/src/dispatch-commands/stored-spelling.ts (storedUpload). It writes its own
# test files, so the same script runs at the switch and at main. For each text it records what
# Dispatch's round trip (POST /api/v1/markdown/round-trip: docs.ReplacementRendering for an
# existing document, docs.SeedRendering for a new one) answers, and what the `dispatch artifact`
# inline-content check (storedUpload) does with that answer: sends the text, sends the stored
# spelling, or refuses.
# Usage: PROBE_TEXTS=<texts.json> PROBE_LABEL=<label> bash zz-client-probe.sh
set -uo pipefail
out=${PROBE_DIR:-/work/out}; mkdir -p "$out"
label=${PROBE_LABEL:?}
texts=${PROBE_TEXTS:?}
mkdir -p packages/envoy/internal/dispatch/pmdoc/testdata
cp "$texts" packages/envoy/internal/dispatch/pmdoc/testdata/zz-client-texts.json
cat > packages/envoy/internal/dispatch/pmdoc/zz_client_probe_test.go <<'EOF'
package pmdoc_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func zzErr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestZZClientRoundTrip(t *testing.T) {
	raw, err := os.ReadFile("testdata/zz-client-texts.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows [][2]string
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(os.Getenv("PROBE_OUT"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, row := range rows {
		replacement, rerr := docs.ReplacementRendering(row[1])
		seed, serr := docs.SeedRendering(row[1])
		if err := enc.Encode(map[string]any{"name": row[0], "given": row[1], "replacement": replacement, "replacementErr": zzErr(rerr), "seed": seed, "seedErr": zzErr(serr)}); err != nil {
			t.Fatal(err)
		}
	}
}
EOF
cat > packages/envoy-client/zz-client-probe.ts <<'EOF'
import { readFileSync, writeFileSync } from "node:fs";
import { storedUpload } from "./src/dispatch-commands/stored-spelling";

const rows = readFileSync(process.env.PROBE_IN as string, "utf8").trim().split("\n").map((line) => JSON.parse(line));
const verdict = (given: string, stored: string, err: string) => {
  if (err !== "") return { server: err };
  const upload = storedUpload(given, stored, "spec.md");
  if ("refusal" in upload) return { client: "refused", why: upload.refusal.split("\n")[0] };
  return { client: upload.sent === given ? "sends the text" : "sends the stored spelling", reordered: upload.reordered.length };
};
writeFileSync(
  process.env.PROBE_OUT as string,
  `${rows.map((row) => JSON.stringify({ name: row.name, existing: verdict(row.given, row.replacement, row.replacementErr), newDocument: verdict(row.given, row.seed, row.seedErr) })).join("\n")}\n`
);
EOF
(cd packages/envoy && PROBE_OUT="$out/roundtrip-$label.jsonl" go test -count=1 -run '^TestZZClientRoundTrip$' ./internal/dispatch/pmdoc/ > "$out/roundtrip-$label.log" 2>&1); echo "$(date -u +%FT%TZ) $label round trip exit $?" | tee -a "$out/status.txt"
(cd packages/envoy-client && PROBE_IN="$out/roundtrip-$label.jsonl" PROBE_OUT="$out/client-$label.jsonl" bun zz-client-probe.ts > "$out/client-$label.log" 2>&1); echo "$(date -u +%FT%TZ) $label client check exit $?" | tee -a "$out/status.txt"
rm -f packages/envoy/internal/dispatch/pmdoc/zz_client_probe_test.go packages/envoy/internal/dispatch/pmdoc/testdata/zz-client-texts.json packages/envoy-client/zz-client-probe.ts
ZZEOF
PROBE_DIR="$out" PROBE_LABEL=main PROBE_TEXTS=/work/tmp/zz-texts.json bash /work/tmp/zz-client-probe.sh
cp /work/tmp/zz-texts.json "$out/texts.json"
(cd "$out" && find . -maxdepth 1 -type f ! -name SHA256SUMS | LC_ALL=C sort | xargs sha256sum > SHA256SUMS)

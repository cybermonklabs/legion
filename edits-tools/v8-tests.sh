cd packages/envoy; B=$PWD/internal/dispatch/editorengine/bundle; export GIT_PAGER=cat
(cd .. && cd proof-editor && { [ -d node_modules ] || (cd ../.. && /work/bin/rt-npm-cache bun install --frozen-lockfile 2>&1 | tail -1); } && bun scripts/build-engine-bundle.ts --out "$B/engine.js" && bun scripts/engine-answers.ts --engine "$B/engine.js" --out "$B/start.json"); ls -la "$B" | tail -3
perl -pi -e 's/deps\.Text = doctext\.Go\(\)/deps.Text = editorOfTests()/' internal/dispatch/docs/service.go
cat > internal/dispatch/docs/editor_of_tests.go <<'GO'
package docs

import (
	"context"
	"fmt"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/editorcode"
	"github.com/sjawhar/envoy/internal/dispatch/editorengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type countedEditor struct{ doctext.Codec }

func (c countedEditor) Editor() (doctext.Editor, bool) { return c, true }

func (c countedEditor) Edit(ctx context.Context, request []byte) ([]byte, error) {
	editor, _ := c.Codec.Editor()
	answer, err := editor.Edit(ctx, request)
	if err != nil {
		fmt.Printf("\n@@unanswered %v\n", err)
	} else {
		fmt.Printf("\n@@answered\n")
	}
	return answer, err
}

var editorOfTests = sync.OnceValue(func() doctext.Codec {
	engine, err := editorengine.New(editorengine.Config{Instances: 2})
	if err != nil {
		panic(err)
	}
	if err := engine.Warm(context.Background()); err != nil {
		panic(err)
	}
	return countedEditor{editorcode.New(engine, pmdoc.ServedSchema)}
})
GO
echo "@@@ v8 $V8_PACKAGE"; export CGO_ENABLED=1
go test -count=1 -json -parallel 1 -timeout 150m -tags 'testhooks editorengine' "./$V8_PACKAGE" -run "^($V8_TESTS)\$" > /tmp/v8.json 2>/tmp/v8.err; tail -15 /tmp/v8.err | cut -c1-500
jq -rs 'def top: .Test|split("/")[0]; [.[]|select(.Test)] | group_by(top)[] | {test:(.[0]|top), end:([.[]|select((.Test|contains("/")|not) and (.Action=="pass" or .Action=="fail" or .Action=="skip"))|.Action][0]), answered:([.[]|select(.Output//""|startswith("@@answered"))]|length), unanswered:([.[]|select(.Output//""|startswith("@@unanswered"))]|length)} | "@@v8 \(.end) \(.answered) \(.unanswered) \(.test)"' /tmp/v8.json > /tmp/v8.txt
cut -d' ' -f2 /tmp/v8.txt | sort | uniq -c; grep -v '^@@v8 pass [1-9]' /tmp/v8.txt | head -400
echo "@@@ v8 failures"; for t in $(awk '$2=="fail"{print $5}' /tmp/v8.txt | head -60); do echo "## $t"; jq -r --arg t "$t" 'select(.Test and (.Test|split("/")[0])==$t and .Action=="output")|.Output|rtrimstr("\n")' /tmp/v8.json | grep -v '^$\|^=== \|@@answered\|^{"time"' | cut -c1-700 | head -14; done
jq -r 'select(.Test|not)|select(.Action=="output")|.Output|rtrimstr("\n")' /tmp/v8.json | tail -4 | cut -c1-300
git checkout -q -- internal/dispatch/docs/service.go; rm internal/dispatch/docs/editor_of_tests.go

package wireparity_test

import (
	"go/ast"
	"go/constant"
	"go/parser"
	"go/printer"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agenthost/delivery"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/testcheckout"
)

func TestTheWireWordsAreTheBusWords(t *testing.T) {
	for _, pair := range [][2]string{
		{delivery.HeaderSubject, bus.RelayHeaderSubject},
		{delivery.HeaderStreamSeq, bus.RelayHeaderStreamSeq},
		{delivery.HeaderStreamID, bus.RelayHeaderStreamID},
		{delivery.HeaderGap, bus.RelayHeaderGap},
		{delivery.HeaderGapStreamID, bus.RelayHeaderGapStreamID},
		{delivery.HeaderGapStreamSeq, bus.RelayHeaderGapStreamSeq},
		{delivery.HeaderProbe, bus.ConnectionProbeHeader},
		{delivery.ReplyReceived, bus.RelayReplyReceived},
		{delivery.ReplyProgress, bus.RelayReplyProgress},
		{delivery.ReplyDone, bus.RelayReplyDone},
		{delivery.ReplyNak, bus.RelayReplyNak},
		{delivery.PublishDedupePrefix, bus.PublishDedupePrefix},
		{delivery.DispatchTopicPrefix, bus.DispatchTopicPrefix},
	} {
		if pair[0] != pair[1] {
			t.Errorf("delivery has %q where the bus has %q", pair[0], pair[1])
		}
	}
	if delivery.ConsumerAckWait != bus.SessionConsumerAckWait {
		t.Errorf("ConsumerAckWait = %v, the bus has %v", delivery.ConsumerAckWait, bus.SessionConsumerAckWait)
	}
}

func TestTheBoundsAreTheBesideBounds(t *testing.T) {
	root := testcheckout.RepositoryRoot(t)
	beside := filepath.Join(root, "packages/envoy/internal/beside")
	pictures := goConstants(t, filepath.Join(beside, "pictures.go"))
	mail := goConstants(t, filepath.Join(beside, "mail.go"))
	for name, want := range map[string]int64{
		"picturesMost":      delivery.PicturesMost,
		"pictureMostBytes":  delivery.PictureMostBytes,
		"picturesMostBytes": delivery.PicturesMostBytes,
		"picturesWait":      int64(delivery.PicturesWait),
	} {
		checkInt(t, "beside/pictures.go", name, pictures[name], want)
	}
	checkInt(t, "beside/names.go", "namesKept", goConstants(t, filepath.Join(beside, "names.go"))["namesKept"], int64(delivery.NamesKept))
	checkInt(t, "beside/local.go", "recentMost", goConstants(t, filepath.Join(beside, "local.go"))["recentMost"], delivery.RecentMost)
	if got := mail["holdEvery"]; got != "bus.SessionConsumerAckWait / 3" || delivery.HoldEvery != bus.SessionConsumerAckWait/3 {
		t.Errorf("beside/mail.go has holdEvery = %s; delivery has %v", got, delivery.HoldEvery)
	}
	if got := evaluate(t, mail["gapText"]); constant.StringVal(got) != delivery.GapText {
		t.Errorf("beside/mail.go gapText = %q\ndelivery GapText = %q", constant.StringVal(got), delivery.GapText)
	}
	checkString(t, "legionacp/join.go", goConstants(t, filepath.Join(root, "packages/envoy/legionacp/join.go"))["ActorLegion"], delivery.ActorLegion)
}

func TestTheLedgerLimitIsTheClientLimit(t *testing.T) {
	source, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), "packages/envoy-client/src/delivery-ledger.ts"))
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`(?m)^export const DELIVERY_LEDGER_LIMIT = ([0-9_]+);$`).FindSubmatch(source)
	if found == nil {
		t.Fatal("delivery-ledger.ts declares no DELIVERY_LEDGER_LIMIT")
	}
	limit, err := strconv.ParseInt(string(found[1]), 0, 64)
	if err != nil || limit != delivery.LedgerLimit {
		t.Fatalf("DELIVERY_LEDGER_LIMIT = %s; delivery has %d", found[1], delivery.LedgerLimit)
	}
	if !regexp.MustCompile(`(?m)^export const DELIVERY_LEDGER_TTL_MS = DELIVERY_DUPLICATE_WINDOW_MS;$`).Match(source) {
		t.Fatal("DELIVERY_LEDGER_TTL_MS is no longer the delivery duplicate window")
	}
	if delivery.LedgerKept != 72*time.Hour {
		t.Fatalf("LedgerKept = %v", delivery.LedgerKept)
	}
}

func goConstants(t *testing.T, path string) map[string]string {
	t.Helper()
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, declared := range file.Decls {
		group, ok := declared.(*ast.GenDecl)
		if !ok || group.Tok != token.CONST {
			continue
		}
		for _, spec := range group.Specs {
			one := spec.(*ast.ValueSpec)
			for i, name := range one.Names {
				if i < len(one.Values) {
					var text strings.Builder
					if err := printer.Fprint(&text, files, one.Values[i]); err != nil {
						t.Fatal(err)
					}
					out[name.Name] = text.String()
				}
			}
		}
	}
	return out
}

func evaluate(t *testing.T, expression string) constant.Value {
	t.Helper()
	if expression == "" {
		t.Fatal("the source declares no such constant")
	}
	expression = strings.NewReplacer("time.Hour", "3600000000000", "time.Second", "1000000000").Replace(expression)
	value, err := types.Eval(token.NewFileSet(), nil, token.NoPos, expression)
	if err != nil || value.Value == nil {
		t.Fatalf("%s: %v", expression, err)
	}
	return value.Value
}

func checkInt(t *testing.T, file, name, expression string, want int64) {
	t.Helper()
	got, exact := constant.Int64Val(evaluate(t, expression))
	if !exact || got != want {
		t.Errorf("%s has %s = %s (%d); delivery has %d", file, name, expression, got, want)
	}
}

func checkString(t *testing.T, file, expression, want string) {
	t.Helper()
	if got := constant.StringVal(evaluate(t, expression)); got != want {
		t.Errorf("%s has %q; delivery has %q", file, got, want)
	}
}

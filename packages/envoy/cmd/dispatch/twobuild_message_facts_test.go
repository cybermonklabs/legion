//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

const (
	messageFactsBuildsVariable = "DISPATCH_MESSAGE_FACTS_BUILDS"
	messageFactsSource         = "page_update_size.go"
)

var messageFactsSetting = regexp.MustCompile(`(?m)^const recordNewMessageFacts = (?:true|false)$`)

func messageFactsBuild(t *testing.T, records bool) twoBuildExecutable {
	t.Helper()
	setting := fmt.Sprintf("const recordNewMessageFacts = %t", records)
	dir, commit := twoBuildCurrentSource(t)
	build := twoBuildExecutable{input: twoBuildInput{Directory: dir, CheckoutCommit: commit, Control: "source-overlay " + setting}}
	if builds, declared := os.LookupEnv(messageFactsBuildsVariable); declared {
		variant := filepath.Join(builds, strconv.FormatBool(records))
		source, err := os.ReadFile(filepath.Join(variant, messageFactsSource))
		if err != nil {
			t.Fatalf("%s holds no build with %q: %v", messageFactsBuildsVariable, setting, err)
		}
		if got := messageFactsSetting.FindAllString(string(source), -1); len(got) != 1 || got[0] != setting {
			t.Fatalf("the declared build's %s holds the settings %q, want %q alone", messageFactsSource, got, setting)
		}
		build.path = filepath.Join(variant, "envoy-dispatch")
		return build
	}
	checkout, err := testcheckout.Find()
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(checkout, "..", "..", "internal", "dispatch", "docs", messageFactsSource)
	original, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if count := len(messageFactsSetting.FindAll(original, -1)); count != 1 {
		t.Fatalf("%s holds %d settings of recordNewMessageFacts, want one", source, count)
	}
	tmp := t.TempDir()
	changed, overlay := filepath.Join(tmp, messageFactsSource), filepath.Join(tmp, "overlay.json")
	if err := os.WriteFile(changed, messageFactsSetting.ReplaceAll(original, []byte(setting)), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]map[string]string{"Replace": {source: changed}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(overlay, data, 0o600); err != nil {
		t.Fatal(err)
	}
	build.path = cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch", Flags: []string{"-tags", serverTag, "-overlay", overlay}})
	return build
}

type factsProcess struct {
	*dispatchProcess
	records bool
}

type factsPair struct {
	database *store.Store
	project  string
	off, on  factsProcess
}

func startFactsPair(t *testing.T) factsPair {
	t.Helper()
	b := newTwoBuilds(t)
	builds := map[bool]twoBuildExecutable{false: messageFactsBuild(t, false), true: messageFactsBuild(t, true)}
	dispatchSlots.reserve(t, 2)
	start := func(records bool) factsProcess {
		p := builds[records].start(t, b.databaseURL(t), b.options(checkedPageSettleEnv))
		waitTwoBuildHealthy(t, p)
		return factsProcess{dispatchProcess: p, records: records}
	}
	pair := factsPair{database: b.database, project: uniqueProjectKey(t, "FACT"), off: start(false), on: start(true)}
	pair.on.createProject(t, pair.project, "Waiting messages beside another build")
	return pair
}

const (
	factsClient crdt.ClientID = 1003

	factsDeletion = 10_000
	factsPiece    = 4500
)

func (p factsPair) openDocument(t *testing.T, through factsProcess, title string) (id string, state []byte) {
	t.Helper()
	const size = pmdoc.MaxDocumentBytes - 600
	paragraph := strings.Repeat("word ", 199) + "word\n\n"
	var spec strings.Builder
	spec.WriteString(strings.Repeat("a", factsDeletion+10) + "\n\n")
	for spec.Len()+2*len(paragraph) <= size {
		spec.WriteString(paragraph)
	}
	spec.WriteString(strings.Repeat("w", size-spec.Len()-1) + "\n")
	paragraphs := strings.Split(strings.TrimSuffix(spec.String(), "\n"), "\n\n")
	_, id = through.createIssueIn(t, p.project, title, paragraphs[0]+"\n")
	page := checkedPageRoom(t, through.dispatchProcess, id)
	const fixtureClient crdt.ClientID = 1000
	writer := checkedPageCopy(t, crdt.EncodeStateAsUpdateV1(checkedPageRoomDoc(t, page), nil), fixtureClient)
	other := p.off
	if !through.records {
		other = p.on
	}
	observer := checkedPageRoom(t, other.dispatchProcess, id)
	fragment := writer.GetXmlFragment("prosemirror")
	for start := 1; start < len(paragraphs); start += 64 {
		update := docspeer.Transact(writer, func(txn *crdt.Transaction) {
			for _, text := range paragraphs[start:min(start+64, len(paragraphs))] {
				paragraph, run := crdt.NewYXmlElement("paragraph"), crdt.NewYXmlText()
				fragment.InsertElement(txn, fragment.Len(), paragraph)
				paragraph.InsertText(txn, 0, run)
				run.Insert(txn, 0, text, nil)
			}
		})
		sendFactsUpdate(t, page, "the fixture's next paragraphs", update)
		want := writer.StateVector()[fixtureClient]
		testwait.Until(t, "the other process to hold the fixture's next paragraphs", func() (uint64, bool) {
			clock := observer.Doc.StateVector()[fixtureClient]
			return clock, clock == want
		})
	}
	final := checkedPageRoomDoc(t, observer)
	requireCheckedPageSame(t, final, writer, "the other process's completed fixture")
	if got := other.documentText(t, id); got != spec.String() {
		t.Fatalf("the completed fixture's Markdown differs from the intended %d-byte document: got %d bytes", spec.Len(), len(got))
	}
	if got := len(through.documentText(t, id)); got < size-100 || got > size+100 {
		t.Fatalf("the document's text is %d bytes, want about %d", got, size)
	}
	return id, crdt.EncodeStateAsUpdateV1(final, nil)
}

func factsParagraph(t *testing.T, state []byte, client crdt.ClientID, text string) []byte {
	t.Helper()
	doc := checkedPageCopy(t, state, client)
	fragment := doc.GetXmlFragment("prosemirror")
	return docspeer.Transact(doc, func(txn *crdt.Transaction) {
		paragraph, run := crdt.NewYXmlElement("paragraph"), crdt.NewYXmlText()
		fragment.InsertElement(txn, 0, paragraph)
		paragraph.InsertText(txn, 0, run)
		run.Insert(txn, 0, text, nil)
	})
}

func factsText(t *testing.T, doc *crdt.Doc, prefix string) *crdt.YXmlText {
	t.Helper()
	for _, child := range doc.GetXmlFragment("prosemirror").Children() {
		element, ok := child.(*crdt.YXmlElement)
		if !ok {
			continue
		}
		for _, inner := range element.Children() {
			if run, ok := inner.(*crdt.YXmlText); ok && strings.HasPrefix(run.ToString(), prefix) {
				return run
			}
		}
	}
	t.Fatalf("the document holds no paragraph that starts %q", prefix)
	return nil
}

func sendFactsUpdate(t *testing.T, page *docstest.Peer, what string, update []byte) {
	t.Helper()
	if err := page.Write(ygsync.EncodeUpdate(update)); err != nil {
		t.Fatalf("send %s: %v", what, err)
	}
}

type storedMessageFacts struct {
	ranges, sized   int
	growth, visible int64
}

func (p factsPair) awaitFacts(t *testing.T, id, what string, holds func(storedMessageFacts) bool) storedMessageFacts {
	t.Helper()
	return testwait.Until(t, what, func() (storedMessageFacts, bool) {
		var facts storedMessageFacts
		if err := p.database.Pool.QueryRow(context.Background(), `
			select count(*), count(text_growth), coalesce(min(text_growth), 0), coalesce(min(visible_bytes), 0)
			from doc_guarded_ranges where artifact_id = $1 and client = $2
		`, id, int64(factsClient)).Scan(&facts.ranges, &facts.sized, &facts.growth, &facts.visible); err != nil {
			t.Fatalf("read the waiting message's facts: %v", err)
		}
		return facts, holds(facts)
	})
}

func (p factsPair) requireVerdict(t *testing.T, page *docstest.Peer, id string, before, after uint64, lands bool) {
	t.Helper()
	refusals := func() int {
		var count int
		if err := p.database.Pool.QueryRow(context.Background(), `
			select count(*) from doc_refused_clients where artifact_id = $1 and client = $2
		`, id, int64(factsClient)).Scan(&count); err != nil {
			t.Fatalf("read the refused clients: %v", err)
		}
		return count
	}
	clock := func() uint64 { return page.Doc.StateVector()[factsClient] }
	if lands {
		testwait.Until(t, "the waiting part to land, or to be refused", func() (uint64, bool) {
			return clock(), clock() == after || refusals() > 0
		})
	} else {
		testwait.Until(t, "the waiting part to be refused, or to land", func() (int, bool) {
			return refusals(), refusals() > 0 || clock() == after
		})
	}
	want := before
	if lands {
		want = after
	}
	if got, refused := clock(), refusals(); got != want || refused > 0 == lands {
		t.Fatalf("the message is in the document through clock %d with %d refusals, want clock %d and refused %t", got, refused, want, !lands)
	}
	p.awaitFacts(t, id, "the message's stored ranges to end", func(facts storedMessageFacts) bool { return facts.ranges == 0 })
	requireCheckedPageOpenPeer(t, page, "the page that sent the missing paragraph")
}

func TestAWaitingMessageIsJudgedByWhatItsFirstProcessStored(t *testing.T) {
	t.Parallel()
	const inserted = 4096
	pair := startFactsPair(t)
	for _, first := range []factsProcess{pair.off, pair.on} {
		for _, lander := range []factsProcess{pair.off, pair.on} {
			t.Run(fmt.Sprintf("stored with facts %t, landed by a process that records them %t", first.records, lander.records), func(t *testing.T) {
				id, state := pair.openDocument(t, first, "A message that waits as a whole")
				missing := factsParagraph(t, state, 1001, "First.")
				writer := checkedPageCopy(t, state, factsClient)
				checkedPageApply(t, writer, missing)
				run := factsText(t, writer, "First.")
				message := docspeer.Transact(writer, func(txn *crdt.Transaction) { run.Insert(txn, 0, strings.Repeat("f", inserted), nil) })
				sendFactsUpdate(t, checkedPageRoom(t, first.dispatchProcess, id), "the message", message)
				facts := pair.awaitFacts(t, id, "the message to be stored", func(facts storedMessageFacts) bool { return facts.ranges > 0 })
				want := storedMessageFacts{ranges: facts.ranges}
				if first.records {
					want.sized = facts.ranges
				}
				if facts != want {
					t.Fatalf("the message is stored as %+v, want %+v", facts, want)
				}

				page := checkedPageRoom(t, lander.dispatchProcess, id)
				checkedPageApply(t, page.Doc, missing)
				sendFactsUpdate(t, page, "the missing paragraph", missing)
				pair.requireVerdict(t, page, id, 0, inserted, !first.records)
			})
		}
	}
	stop(t, pair.off.dispatchProcess, pair.on.dispatchProcess)
}

func TestAProcessThatRecordsNoFactsKeepsTheFactsItFinds(t *testing.T) {
	t.Parallel()
	pair := startFactsPair(t)
	for _, row := range []struct {
		rest  int
		last  factsProcess
		lands bool
	}{
		{5000, pair.on, true},
		{6500, pair.off, false},
	} {
		t.Run(fmt.Sprintf("%d more characters, judged by a process that records facts %t", row.rest, row.last.records), func(t *testing.T) {
			id, state := pair.openDocument(t, pair.on, "A message that lands in two parts")
			first, second := factsParagraph(t, state, 1001, "First."), factsParagraph(t, state, 1002, "Second.")
			writer := checkedPageCopy(t, state, factsClient)
			checkedPageApply(t, writer, first, second)
			opening, inFirst, inSecond := factsText(t, writer, "aaaa"), factsText(t, writer, "First."), factsText(t, writer, "Second.")
			message := docspeer.Transact(writer, func(txn *crdt.Transaction) {
				opening.Delete(txn, 0, factsDeletion)
				inFirst.Insert(txn, 0, strings.Repeat("f", factsPiece), nil)
				inSecond.Insert(txn, 0, strings.Repeat("s", row.rest), nil)
			})
			sendFactsUpdate(t, checkedPageRoom(t, pair.on.dispatchProcess, id), "the message", message)
			pair.awaitFacts(t, id, "the message to be stored with the credit for its deletion", func(facts storedMessageFacts) bool {
				return facts.ranges > 0 && facts == storedMessageFacts{ranges: facts.ranges, sized: facts.ranges, growth: -factsDeletion}
			})

			page := checkedPageRoom(t, pair.off.dispatchProcess, id)
			checkedPageApply(t, page.Doc, first)
			sendFactsUpdate(t, page, "the first missing paragraph", first)
			pair.awaitFacts(t, id, "the process that records no facts to store the landed part's facts", func(facts storedMessageFacts) bool {
				return facts.ranges > 0 && facts == storedMessageFacts{ranges: facts.ranges, sized: facts.ranges, growth: factsPiece - factsDeletion, visible: factsPiece}
			})

			last := checkedPageRoom(t, row.last.dispatchProcess, id)
			testwait.Until(t, "the judging process to hold the landed part", func() (uint64, bool) {
				clock := last.Doc.StateVector()[factsClient]
				return clock, clock == factsPiece
			})
			checkedPageApply(t, last.Doc, second)
			sendFactsUpdate(t, last, "the second missing paragraph", second)
			pair.requireVerdict(t, last, id, factsPiece, uint64(factsPiece+row.rest), row.lands)
		})
	}
	stop(t, pair.off.dispatchProcess, pair.on.dispatchProcess)
}

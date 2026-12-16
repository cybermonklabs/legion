package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// perBuild is what a case expects on the ordinary build and on a build that creates math.
type perBuild[T any] struct {
	ordinary, creating T
}

// alike is what a case expects alike on both builds.
func alike[T any](value T) perBuild[T] {
	return perBuild[T]{ordinary: value, creating: value}
}

// on is what the build expects that creating names.
func (b perBuild[T]) on(creating bool) T {
	if creating {
		return b.creating
	}
	return b.ordinary
}

// drawnAs reports whether tree is want, a tree a case writes out, or no tree where want is empty.
func drawnAs(t *testing.T, tree json.RawMessage, want string) bool {
	t.Helper()
	if want == "" {
		return tree == nil
	}
	return tree != nil && jsonEqual(t, tree, want)
}

// documentFaults is a document service whose read of the blocks of asks meets a failed room once
// roomFailed is set, and a transaction a failed statement aborted once aborted is set, each answered
// as docs.Service.AskRenderings answers it. A read that may wait for the failed room's recovery
// waits for the room's eviction, here already done, and then reads the document again
// (awaitRoomRecovery), and is counted in waited; a read marked docs.WithoutRecoveryWait is answered
// at once ErrServiceUnavailable around the room's cause. A read that joined the aborted transaction
// is answered ErrServiceUnavailable around the store's refusal of its statement (transactionAborted).
type documentFaults struct {
	docs.API
	roomFailed atomic.Bool
	aborted    atomic.Bool
	waited     atomic.Int64
}

func (d *documentFaults) AskRenderings(ctx context.Context, artifactID string, blockIDs []string) (map[string]docs.AskBlockRendering, error) {
	switch {
	case d.aborted.Load():
		refused := &pgconn.PgError{Code: "25P02", Message: "current transaction is aborted, commands ignored until end of transaction block"}
		return nil, fmt.Errorf("%w: %w", docs.ErrServiceUnavailable, refused)
	case d.roomFailed.Load() && !docs.WaitsForRoomRecovery(ctx):
		return nil, fmt.Errorf("%w: %w", docs.ErrServiceUnavailable, errors.New("the room's update failed"))
	case d.roomFailed.Load():
		d.waited.Add(1)
	}
	return d.API.AskRenderings(ctx, artifactID, blockIDs)
}

// matrixAsk is a copiedAsk read through its server's own display reader (served), seeded on the
// build creating names: the document its ask stands in, the answer its ask was given, and the
// fixtures each failure of a read of that document is set on, the outermost first (reads, held,
// faults); and labeled, a block ask a build that creates math answered with the label `Pick x^2 now`,
// whose formula that answer stored, with that answer.
type matrixAsk struct {
	copiedAsk
	creating      bool
	served        *server
	document      string
	answered      model.AskAnswer
	held          *heldDocumentReads
	faults        *documentFaults
	labeled       string
	labeledAnswer model.AskAnswer
}

func newMatrixAsk(t *testing.T, creating bool) matrixAsk {
	t.Helper()
	handler, database, served := blockAskServer(t)
	fixture := matrixAsk{copiedAsk: copiedAsk{handler: handler, database: database, question: "Ship $x^2$ now?"}, creating: creating, served: served}
	if creating {
		fixture.question = "Ship x^2 now?"
	}
	// An answer writes its ask's block, which arms a settlement that writes the document's next
	// version in the background, stamped by whichever build is current when it runs. So the label's
	// ask, which a build that creates math answers, is seeded and settled first, and the copied ask's
	// document holds versions of the build under test alone. seedBlockAsk makes the project TEST, so
	// the label's ask takes a project of its own.
	func() {
		defer pmdoc.CreateStagedForTest()()
		labeled := createInteractionIssue(t, handler, "FORM", "Formula label", "Context\n")
		written := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+labeled.PrimaryArtifactID+"/edits", map[string]any{
			"actor": sessionActor(),
			"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": ":::ask{#which urgency=\"med\"}\nWhich one?\n\n- Pick $x^2$ now\n- No\n:::\n"}},
		})
		if written.Code != http.StatusOK {
			t.Fatalf("write the formula label's ask block: status=%d body=%s", written.Code, written.Body.String())
		}
		awaitIndexedAskBlock(t, handler, labeled.PrimaryArtifactID, "which", "Which one?")
		fixture.labeled = blockAskID(t, handler, labeled.Key, "which")
		fixture.labeledAnswer = answerSearchAsk(t, handler, fixture.labeled, map[string]any{"selected": []string{"Pick x^2 now"}})
		awaitSettled(t, database, labeled.PrimaryArtifactID)
	}()
	issue, ask := seedBlockAsk(t, handler, "Copied sources", "ship",
		":::ask{#ship urgency=\"med\"}\nShip $x^2$ now?\n\n- Pick \\$n\\$\n- No\n:::\n", fixture.question)
	fixture.issue, fixture.ask, fixture.document = issue.Key, ask, issue.PrimaryArtifactID
	fixture.answered = answerSearchAsk(t, handler, ask, map[string]any{"selected": []string{"Pick $n$"}, "text": "Use $x$"})
	answers := askPartIDs(t, database, ask)[refs.AskAnswerPart]
	if len(answers) != 1 {
		t.Fatalf("the answered block ask holds the answer parts %v, want one", answers)
	}
	fixture.answer = answers[0]
	awaitSettled(t, database, fixture.document)
	var readsMath bool
	if err := database.Pool.QueryRow(context.Background(), `select `+documentReadsMathSQL("$1::uuid"), fixture.document).Scan(&readsMath); err != nil {
		t.Fatalf("read whether the copied ask's document reads math by its stamp: %v", err)
	}
	if readsMath != creating {
		t.Fatalf("the copied ask's document reads math by its newest version's stamp: %t, want %t, its build's", readsMath, creating)
	}
	fixture.faults = &documentFaults{API: served.deps.Docs}
	fixture.held = &heldDocumentReads{API: fixture.faults}
	fixture.reads = &askBlockReads{API: fixture.held}
	served.deps.Docs = fixture.reads
	return fixture
}

// resolveLive is the resolve of reader, a live event's, which must return within the relay's own
// bound on a document read and the slack a frame's encode takes beside it. A read it leaves running
// ends with its context, which the test ends before its cleanups wait for the read.
func resolveLive(t *testing.T, reader *displayTreeReader) error {
	t.Helper()
	resolved, finished := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(finished)
		resolved <- reader.resolve()
	}()
	testcleanup.Add(t, func() { testwait.Receive(t, "the live read to return", finished) })
	bound := liveDocumentReadTimeout + liveFrameSlack
	err, returned := testwait.Within(resolved, bound)
	if !returned {
		t.Fatalf("the live read had not returned %s after it began", bound)
	}
	return err
}

// The display reader draws every text in the grammar its origin names, and each case below writes
// out the tree it draws on the ordinary build and on a build that creates math. Request input and
// the server's own unstamped text read in the build's input grammar; a block's flat text in the
// base grammar on every build; a rendering, and a stored version, in the grammar its render or its
// stamp names; and a head read as the cut it is draws no formula its cut left open. The zero Text,
// an unset field's, registers nothing through any registration method and asks no grammar.
//
// A copy of a block ask's text draws as its ask does: a whole copy of the question from the ask's
// document where the document reads math by its stamp, and otherwise as its row's flat text, read
// from no document; a head of the question, and a question its document no longer holds, as their
// flat text; the answer part with its chosen labels' flat text and the answerer's words read apart
// where the two read in different grammars; and a chosen label from the rendering its answer stored,
// where it stored one. A request's read of a document whose room failed waits out the room's
// recovery and draws from the document. Where the read of the ask's document fails - its store, its
// fold, a failed room a live read does not wait for, the live read's bound, an aborted transaction -
// the copy draws its row's flat text and the answer is degraded, and only a request that ended fails
// the read.
func TestTheDisplayReaderReadsEachOriginOnBothBuilds(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	const (
		escapedDollarsTree = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Cost $n$ now"}]}]}`
		dollarsAsTextTree  = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"What is $x$?"}]}]}`
		inlineFormulaTree  = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"What is "},` +
			`{"type":"math_inline","content":[{"type":"text","text":"x"}]},{"type":"text","text":"?"}]}]}`
		strongTree = `{"type":"doc","content":[{"type":"paragraph","content":[` +
			`{"type":"text","text":"Pay","marks":[{"type":"strong","attrs":{"marker":"*"}}]}]}]}`
		orderedListTree = `{"type":"doc","content":[{"type":"ordered_list","content":[{"type":"list_item","attrs":{"spread":false},` +
			`"content":[{"type":"paragraph","content":[{"type":"text","text":"First"}]}]}]}]}`
		openDollarTree = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"What is $x"}]}]}`
		openFenceTree  = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"What is"}]},` +
			`{"type":"paragraph","content":[{"type":"text","text":"$$ x"}]}]}`
		openTextGroupTree = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Cost $\\text{if $x>0$"}]}]}`

		ordinaryQuestionTree = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Ship $x^2$ now?"}]}]}`
		creatingQuestionTree = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Ship x^2 now?"}]}]}`
		questionFormulaTree  = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Ship "},` +
			`{"type":"math_inline","content":[{"type":"text","text":"x^2"}]},{"type":"text","text":" now?"}]}]}`
		ordinaryHeadTree  = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Ship $x^2"}]}]}`
		creatingHeadTree  = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Ship x^2"}]}]}`
		hiddenCommentTree = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Ship $n$ now?"}]},` +
			`{"type":"bullet_list","content":[{"type":"list_item","attrs":{"checked":true,"spread":false},"content":[{"type":"paragraph"}]}]},` +
			`{"type":"paragraph","content":[{"type":"text","text":"Done."}]}]}`
		staleQuestionTree   = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Ship $y$ now?"}]}]}`
		staleAnswerPartTree = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Pick $n$ - Use $z$"}]}]}`
		flatLabelTree       = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Pick $n$"}]}]}`
		storedLabelTree     = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Pick "},` +
			`{"type":"math_inline","content":[{"type":"text","text":"x^2"}]},{"type":"text","text":" now"}]}]}`
	)
	const (
		openDollarHead = "What is $x"
		openFenceHead  = "What is\n\n$$\nx"
		// A head of `Cost $\text{if $x>0$} y$ now`, one formula, cut inside its text group. Read uncut in
		// the math grammar, its first dollar meets the next with a space before it and closes nothing,
		// and the group's own `$x>0$` then pairs, a formula of part of the source; read as the cut it
		// is, the group the cut left open fails that first try and every later one on the line.
		openTextGroupHead = `Cost $\text{if $x>0$`
		commented         = "Ship $n$ now?\n\n- [x] <!-- -->\n\nDone."
		staleQuestion     = "Ship $y$ now?"
	)
	mathStamp := pmdoc.MathRendererVersion
	flatQuestion := perBuild[string]{ordinary: ordinaryQuestionTree, creating: creatingQuestionTree}

	type originRead struct {
		text pmdoc.Text
		want perBuild[string]
	}
	origins := []struct {
		name  string
		reads []originRead
	}{
		{"request input (InputText): a formula only where the build creates math", []originRead{
			{pmdoc.InputText(`Cost \$n\$ now`), alike(escapedDollarsTree)},
			{pmdoc.InputText("What is $x$?"), perBuild[string]{ordinary: dollarsAsTextTree, creating: inlineFormulaTree}},
			{pmdoc.InputText("**Pay**"), alike(strongTree)},
			{pmdoc.InputText("1. First"), alike(orderedListTree)},
		}},
		{"unstamped server text (ServerText): a formula only where the build creates math", []originRead{
			{pmdoc.ServerText(`Cost \$n\$ now`), alike(escapedDollarsTree)},
			{pmdoc.ServerText("What is $x$?"), perBuild[string]{ordinary: dollarsAsTextTree, creating: inlineFormulaTree}},
			{pmdoc.ServerText("**Pay**"), alike(strongTree)},
			{pmdoc.ServerText("1. First"), alike(orderedListTree)},
		}},
		{"a block's flat text (FlatText): its dollars as text, alike on both builds", []originRead{
			{pmdoc.FlatText(`Cost \$n\$ now`), alike(escapedDollarsTree)},
			{pmdoc.FlatText("What is $x$?"), alike(dollarsAsTextTree)},
			{pmdoc.FlatText("**Pay**"), alike(strongTree)},
			{pmdoc.FlatText("1. First"), alike(orderedListTree)},
		}},
		{"a rendering in the math grammar (RenderedText true): a formula, alike on both builds", []originRead{
			{pmdoc.RenderedText(`Cost \$n\$ now`, true), alike(escapedDollarsTree)},
			{pmdoc.RenderedText("What is $x$?", true), alike(inlineFormulaTree)},
			{pmdoc.RenderedText("**Pay**", true), alike(strongTree)},
			{pmdoc.RenderedText("1. First", true), alike(orderedListTree)},
		}},
		{"a rendering in the base grammar (RenderedText false): its dollars as text, alike on both builds", []originRead{
			{pmdoc.RenderedText(`Cost \$n\$ now`, false), alike(escapedDollarsTree)},
			{pmdoc.RenderedText("What is $x$?", false), alike(dollarsAsTextTree)},
			{pmdoc.RenderedText("**Pay**", false), alike(strongTree)},
			{pmdoc.RenderedText("1. First", false), alike(orderedListTree)},
		}},
		{"a version stamped to read math (StoredText): a formula, alike on both builds", []originRead{
			{pmdoc.StoredText(`Cost \$n\$ now`, &mathStamp), alike(escapedDollarsTree)},
			{pmdoc.StoredText("What is $x$?", &mathStamp), alike(inlineFormulaTree)},
			{pmdoc.StoredText("**Pay**", &mathStamp), alike(strongTree)},
			{pmdoc.StoredText("1. First", &mathStamp), alike(orderedListTree)},
		}},
		{"a version no renderer stamped (StoredText nil): its dollars as text, alike on both builds", []originRead{
			{pmdoc.StoredText(`Cost \$n\$ now`, nil), alike(escapedDollarsTree)},
			{pmdoc.StoredText("What is $x$?", nil), alike(dollarsAsTextTree)},
			{pmdoc.StoredText("**Pay**", nil), alike(strongTree)},
			{pmdoc.StoredText("1. First", nil), alike(orderedListTree)},
		}},
		{"a head of What is $x$? ending inside its formula, a lone dollar no grammar pairs cut or not: text, alike on both builds", []originRead{
			{pmdoc.InputText(openDollarHead).Cut(), alike(openDollarTree)},
		}},
		{"heads cut inside a display formula (Cut): its fence and source as text, alike on both builds", []originRead{
			{pmdoc.InputText(openFenceHead).Cut(), alike(openFenceTree)},
			{pmdoc.RenderedText(openFenceHead, true).Cut(), alike(openFenceTree)},
		}},
		{"heads cut inside a formula's text group, whose inner dollars pair where a math grammar reads them uncut (Cut): no formula, alike on both builds", []originRead{
			{pmdoc.InputText(openTextGroupHead).Cut(), alike(openTextGroupTree)},
			{pmdoc.RenderedText(openTextGroupHead, true).Cut(), alike(openTextGroupTree)},
		}},
	}

	type zeroRegistration func(r *displayTreeReader, field *displaymodel.DisplayTree, exact **bool, zero pmdoc.Text)
	var unset struct{ text pmdoc.Text }
	zeros := []struct {
		method   string
		register zeroRegistration
	}{
		{"text", func(r *displayTreeReader, field *displaymodel.DisplayTree, _ **bool, zero pmdoc.Text) {
			r.text(field, zero)
		}},
		{"textIn", func(r *displayTreeReader, field *displaymodel.DisplayTree, _ **bool, zero pmdoc.Text) {
			r.textIn(pmdoc.DisplayBody, field, zero)
		}},
		{"body", func(r *displayTreeReader, field *displaymodel.DisplayTree, _ **bool, zero pmdoc.Text) {
			r.body(field, zero)
		}},
		{"textExact", func(r *displayTreeReader, field *displaymodel.DisplayTree, exact **bool, zero pmdoc.Text) {
			r.textExact(field, exact, zero)
		}},
		{"textInto", func(r *displayTreeReader, field *displaymodel.DisplayTree, _ **bool, zero pmdoc.Text) {
			r.textInto(func(tree json.RawMessage) { *field = displaymodel.DisplayTree(tree) }, zero)
		}},
		{"into", func(r *displayTreeReader, field *displaymodel.DisplayTree, _ **bool, zero pmdoc.Text) {
			r.into(pmdoc.DisplayVersion, func(tree json.RawMessage) { *field = displaymodel.DisplayTree(tree) }, zero)
		}},
		{"textOf with no text", func(r *displayTreeReader, field *displaymodel.DisplayTree, _ **bool, _ pmdoc.Text) {
			r.textOf(field, nil, pmdoc.InputText)
		}},
		{"textOf with an origin that makes no Text", func(r *displayTreeReader, field *displaymodel.DisplayTree, _ **bool, zero pmdoc.Text) {
			held := "Held text"
			r.textOf(field, &held, func(string) pmdoc.Text { return zero })
		}},
	}

	wholeQuestion := func(f matrixAsk, r *displayTreeReader, into func(json.RawMessage)) {
		r.askCopy(pmdoc.DisplayLatest, askRef{ask: f.ask, part: askQuestionPart, block: true}, f.question, into)
	}
	heads := perBuild[string]{ordinary: "Ship $x^2", creating: "Ship x^2"}
	failing := func(flag func(f matrixAsk) *atomic.Bool) func(*testing.T, matrixAsk, context.CancelFunc) func() {
		return func(_ *testing.T, f matrixAsk, _ context.CancelFunc) func() {
			flag(f).Store(true)
			return func() { flag(f).Store(false) }
		}
	}
	copies := []struct {
		name string
		// live reads the copy with a live event's reader (liveEventPage), and again reads it once more
		// with the page's next reader.
		live, again bool
		// meet sets what the read of the copy's sources meets, and answers what puts it back.
		meet     func(t *testing.T, f matrixAsk, end context.CancelFunc) func()
		register func(f matrixAsk, r *displayTreeReader, into func(json.RawMessage))
		want     perBuild[string]
		degraded perBuild[bool]
		// ended is a read that fails with its request's end, and draws no tree.
		ended perBuild[bool]
		// reads is how many reads of the ask's document the reads of the copy make, and waits how many
		// of them waited for a failed room's recovery.
		reads, waits perBuild[int64]
	}{
		{
			name:     "a whole copy of a block ask's question: its document's formula only where the build creates math",
			register: wholeQuestion,
			want:     perBuild[string]{ordinary: ordinaryQuestionTree, creating: questionFormulaTree},
			reads:    perBuild[int64]{creating: 1},
		},
		{
			name: "a head of a block ask's question: the flat text it is cut from, read from no document",
			register: func(f matrixAsk, r *displayTreeReader, into func(json.RawMessage)) {
				r.askCopy(pmdoc.DisplayLatest, askRef{ask: f.ask, part: askQuestionPart, block: true, head: true}, heads.on(f.creating), into)
			},
			want: perBuild[string]{ordinary: ordinaryHeadTree, creating: creatingHeadTree},
		},
		{
			name: "a head holding a hidden task-form comment: its flat text without the comment, alike on both builds",
			register: func(f matrixAsk, r *displayTreeReader, into func(json.RawMessage)) {
				hidden := []int{strings.Index(commented, pmdoc.TaskFormComment)}
				r.askCopy(pmdoc.DisplayLatest, askRef{ask: f.ask, part: askQuestionPart, block: true, head: true, hidden: hidden}, commented, into)
			},
			want: alike(hiddenCommentTree),
		},
		{
			name: "a whole copy of a question its document no longer holds: its row's flat text, alike on both builds",
			meet: func(t *testing.T, f matrixAsk, _ context.CancelFunc) func() {
				const update = `update asks set question = $2 where id = $1::uuid`
				if _, err := f.database.Pool.Exec(context.Background(), update, f.ask, staleQuestion); err != nil {
					t.Fatalf("give the block ask's row a question its document does not hold: %v", err)
				}
				return func() {
					if _, err := f.database.Pool.Exec(context.Background(), update, f.ask, f.question); err != nil {
						t.Errorf("give the block ask's row its document's question again: %v", err)
					}
				}
			},
			register: func(f matrixAsk, r *displayTreeReader, into func(json.RawMessage)) {
				r.askCopy(pmdoc.DisplayLatest, askRef{ask: f.ask, part: askQuestionPart, block: true}, staleQuestion, into)
			},
			want:  alike(staleQuestionTree),
			reads: perBuild[int64]{creating: 1},
		},
		{
			name: "the answer part: its flat label's dollars and its words' formula two runs apart where the build creates math",
			register: func(f matrixAsk, r *displayTreeReader, into func(json.RawMessage)) {
				r.askCopy(pmdoc.DisplayLatest, askRef{ask: f.ask, part: askAnswerPart}, answeredPartWhole, into)
			},
			want: perBuild[string]{ordinary: answeredPartTrees[false], creating: answeredPartTrees[true]},
		},
		{
			name: "a copy of an answer part its ask's answer no longer holds: its flat text, alike on both builds",
			register: func(f matrixAsk, r *displayTreeReader, into func(json.RawMessage)) {
				r.askCopy(pmdoc.DisplayLatest, askRef{ask: f.ask, part: askAnswerPart}, "Pick $n$ - Use $z$", into)
			},
			want: alike(staleAnswerPartTree),
		},
		{
			name: "a chosen label with no stored rendering: its flat text, alike on both builds",
			register: func(f matrixAsk, r *displayTreeReader, into func(json.RawMessage)) {
				r.chosenLabels(pmdoc.DisplayLatest, f.ask, true, nil, f.answered, func(_ int, tree json.RawMessage) { into(tree) })
			},
			want: alike(flatLabelTree),
		},
		{
			name: "a chosen label with a stored rendering: the rendering's formula, alike on both builds",
			register: func(f matrixAsk, r *displayTreeReader, into func(json.RawMessage)) {
				r.chosenLabels(pmdoc.DisplayLatest, f.labeled, true, nil, f.labeledAnswer, func(_ int, tree json.RawMessage) { into(tree) })
			},
			want: alike(storedLabelTree),
		},
		{
			name:     "a whole copy whose document's store fails: its row's flat text, degraded where the build creates math",
			meet:     failing(func(f matrixAsk) *atomic.Bool { return &f.reads.failing }),
			register: wholeQuestion,
			want:     flatQuestion,
			degraded: perBuild[bool]{creating: true},
			reads:    perBuild[int64]{creating: 1},
		},
		{
			name:     "a whole copy whose document's fold faults: its row's flat text, degraded where the build creates math",
			meet:     failing(func(f matrixAsk) *atomic.Bool { return &f.reads.notRead }),
			register: wholeQuestion,
			want:     flatQuestion,
			degraded: perBuild[bool]{creating: true},
			reads:    perBuild[int64]{creating: 1},
		},
		{
			name:     "a whole copy whose document's room failed, which a request's read waits out: its document's formula where the build creates math",
			meet:     failing(func(f matrixAsk) *atomic.Bool { return &f.faults.roomFailed }),
			register: wholeQuestion,
			want:     perBuild[string]{ordinary: ordinaryQuestionTree, creating: questionFormulaTree},
			reads:    perBuild[int64]{creating: 1},
			waits:    perBuild[int64]{creating: 1},
		},
		{
			name:     "a whole copy whose document's room failed, which a live read does not wait for: its row's flat text, degraded where the build creates math",
			live:     true,
			meet:     failing(func(f matrixAsk) *atomic.Bool { return &f.faults.roomFailed }),
			register: wholeQuestion,
			want:     flatQuestion,
			degraded: perBuild[bool]{creating: true},
			reads:    perBuild[int64]{creating: 1},
		},
		{
			name:  "a whole copy whose live read ends at the relay's bound, and the page's next read of it: its row's flat text, degraded where the build creates math",
			live:  true,
			again: true,
			meet: func(_ *testing.T, f matrixAsk, _ context.CancelFunc) func() {
				f.held.held = f.document
				return func() { f.held.held = "" }
			},
			register: wholeQuestion,
			want:     flatQuestion,
			degraded: perBuild[bool]{creating: true},
			reads:    perBuild[int64]{creating: 1},
		},
		{
			name:     "a whole copy whose document's read joined an aborted transaction: its row's flat text, degraded where the build creates math",
			meet:     failing(func(f matrixAsk) *atomic.Bool { return &f.faults.aborted }),
			register: wholeQuestion,
			want:     flatQuestion,
			degraded: perBuild[bool]{creating: true},
			reads:    perBuild[int64]{creating: 1},
		},
		{
			name: "a whole copy whose request ends during its document's read: the ended request's error where the build creates math",
			meet: func(_ *testing.T, f matrixAsk, end context.CancelFunc) func() {
				f.reads.canceling.Store(&end)
				return func() { f.reads.canceling.Store(nil) }
			},
			register: wholeQuestion,
			want:     perBuild[string]{ordinary: ordinaryQuestionTree},
			ended:    perBuild[bool]{creating: true},
			reads:    perBuild[int64]{creating: 1},
		},
	}

	eachBuild(t, func(t *testing.T, creating bool) {
		for _, row := range origins {
			t.Run(row.name, func(t *testing.T) {
				reader := builtDisplayTrees(true)
				fields := make([]displaymodel.DisplayTree, len(row.reads))
				assigned := make([]json.RawMessage, len(row.reads))
				for index, read := range row.reads {
					reader.text(&fields[index], read.text)
					reader.into(pmdoc.DisplayLatest, func(tree json.RawMessage) { assigned[index] = tree }, read.text)
				}
				if err := reader.resolve(); err != nil || reader.degradedAnswer() {
					t.Fatalf("the reader answered the error %v, degraded: %t; want neither", err, reader.degradedAnswer())
				}
				for index, read := range row.reads {
					want := read.want.on(creating)
					if !drawnAs(t, json.RawMessage(fields[index]), want) {
						t.Errorf("the text %q registered with text drew %s, want %s", read.text.Markdown(), fields[index], want)
					}
					if !drawnAs(t, assigned[index], want) {
						t.Errorf("the text %q registered with into drew %s, want %s", read.text.Markdown(), assigned[index], want)
					}
				}
			})
		}

		for _, row := range zeros {
			t.Run("the zero Text through "+row.method+" registers nothing, alike on both builds", func(t *testing.T) {
				reader := builtDisplayTrees(true)
				var field displaymodel.DisplayTree
				var exact *bool
				panicked := func() (recovered any) {
					defer func() { recovered = recover() }()
					row.register(reader, &field, &exact, unset.text)
					return nil
				}()
				if panicked != nil {
					t.Fatalf("registering the zero Text through %s panicked: %v", row.method, panicked)
				}
				if len(reader.texts) != 0 {
					t.Errorf("the zero Text through %s registered %d text(s), want none", row.method, len(reader.texts))
				}
				if err := reader.resolve(); err != nil || reader.degradedAnswer() {
					t.Fatalf("the reader answered the error %v, degraded: %t; want neither", err, reader.degradedAnswer())
				}
				if field != nil || exact != nil {
					t.Errorf("the zero Text through %s filled its field with %s and its verdict with %v, want both left nil", row.method, field, exact)
				}
			})
		}

		fixture := newMatrixAsk(t, creating)
		for _, row := range copies {
			t.Run(row.name, func(t *testing.T) {
				ctx, end := context.WithCancel(t.Context())
				defer end()
				fixture.reads.reads.Store(0)
				fixture.faults.waited.Store(0)
				if row.meet != nil {
					defer row.meet(t, fixture, end)()
				}
				page := fixture.served.liveEventPage(ctx)
				read := func(what string) {
					t.Helper()
					reader := page.trees()
					if !row.live {
						reader = fixture.served.readDisplayTrees(ctx, true)
					}
					var tree json.RawMessage
					row.register(fixture, reader, func(drawn json.RawMessage) { tree = drawn })
					var err error
					if row.live {
						err = resolveLive(t, reader)
					} else {
						err = reader.resolve()
					}
					if want := row.want.on(creating); !drawnAs(t, tree, want) {
						if want == "" {
							want = "no tree"
						}
						t.Errorf("%s drew %s, want %s", what, tree, want)
					}
					if degraded := reader.degradedAnswer(); degraded != row.degraded.on(creating) {
						t.Errorf("%s left the answer degraded: %t, want %t", what, degraded, row.degraded.on(creating))
					}
					switch ended := row.ended.on(creating); {
					case ended && !errors.Is(err, context.Canceled):
						t.Errorf("%s answered the error %v, want its ended request's", what, err)
					case !ended && err != nil:
						t.Errorf("%s answered the error %v, want none", what, err)
					}
				}
				read("the copy")
				if row.again {
					read("the page's next read of the copy")
				}
				if reads := fixture.reads.reads.Load(); reads != row.reads.on(creating) {
					t.Errorf("the reads of the copy read the ask's document %d time(s), want %d", reads, row.reads.on(creating))
				}
				if waited := fixture.faults.waited.Load(); waited != row.waits.on(creating) {
					t.Errorf("%d read(s) of the ask's document waited for its failed room's recovery, want %d", waited, row.waits.on(creating))
				}
			})
		}
	})
}

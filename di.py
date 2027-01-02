import os, sys, subprocess
sys.path.insert(0, os.environ['TMPDIR'] + '/st')
from gitw import *
up = dict(l.split() for l in open(S + '/up.out').read().split('\n') if len(l.split()) == 2 and len(l.split()[1]) == 40)
R = up['references']
r, t = D + 'refs/resolver.go', D + 'refs/resolver_test.go'
new = sub(show(R, r), [
("""// Read is the references that the index of a comment or a question holds of its text body, or of a part
// of it. Its error is that of the code that reads the text, so the caller stores nothing. The text of a
// document it reads as Mentions does.
func (r *Reader) Read(body string) ([]text.Located, error) {
	if r.kind == "artifact" {
		return r.Mentions(body), nil
	}
	located, err := mentions.MentionsByCode(body, r.origins, r, r.source.texts.Code(r.ctx, body))
	if err != nil {
""", """// Read is the references that the index of a source holds of its text body, or of a part of it. Its
// error is that of the code that reads the text, so the caller stores nothing.
func (r *Reader) Read(body string) ([]text.Located, error) {
	located, err := mentions.MentionsByCode(body, r.origins, r, r.source.texts.Code(r.ctx, body))
	if err == nil && r.kind == "artifact" && writesAnswers(body, located) {
		var places []doctext.Places
		if places, err = r.source.texts.Places(r.ctx, doctext.Whole, body); err == nil {
			located = outsideAnswers(located, places[0].Answers)
		}
	}
	if err != nil {
"""),
("""	if len(located) == 0 || !strings.Contains(markdown, ":::") ||
		!strings.Contains(markdown, "answer=") && !strings.Contains(markdown, "selected=") {
		return located
	}
	spans := pmdoc.AnswerAttributeSpans(markdown)
	if len(spans) == 0 {
""", """	if !writesAnswers(markdown, located) {
		return located
	}
	return outsideAnswers(located, pmdoc.AnswerAttributeSpans(markdown))
}

func writesAnswers(markdown string, located []text.Located) bool {
	return len(located) > 0 && strings.Contains(markdown, ":::") &&
		(strings.Contains(markdown, "answer=") || strings.Contains(markdown, "selected="))
}

func outsideAnswers(located []text.Located, spans []pmdoc.AnswerSpan) []text.Located {
	if len(spans) == 0 {
"""),
("""// Reader.Mentions of a document source answers it, and the seed,""", """// Reader.Mentions of a document source answers it, Reader.Read with the answers that the codec finds,
// and the seed,"""),
])
test = '''
func TestADocumentHoldsTheReferencesOutsideTheAnswersThatTheCodecFinds(t *testing.T) {
	t.Parallel()
	const body = ":::ask{#q1 answer=\\"as dispatch://ACME-1 says\\"}\\nSee dispatch://ACME-2.\\n:::\\n"
	for _, test := range []struct {
		name, body, inAnswer string
		failure              error
		want                 []string
		calls                int
	}{
		{"the codec finds an answer", body, "dispatch://ACME-2", nil, []string{"ACME-1"}, 1},
		{"the codec finds none", body, "", nil, []string{"ACME-1", "ACME-2"}, 1},
		{"the codec gives no answer", body, "", doctext.ErrUnavailable, nil, 1},
		{"no block writes an answer", "See dispatch://ACME-2.", "", doctext.ErrUnavailable, []string{"ACME-2"}, 0},
	} {
		calls := 0
		reader := NewReader(t.Context(), nil, model.Actor{}, "artifact", "a-document", testOrigins).ReadingWith(doctext.NewTexts(doctexttest.Codec{
			PlacesFunc: func(_ context.Context, pieces []doctext.Piece) ([]doctext.Places, error) {
				calls++
				places := make([]doctext.Places, len(pieces))
				if at := strings.Index(pieces[0].Markdown, test.inAnswer); test.inAnswer != "" {
					places[0].Answers = []pmdoc.AnswerSpan{{Start: at, End: at + len(test.inAnswer)}}
				}
				return places, test.failure
			},
		}))
		located, err := reader.Read(test.body)
		var keys []string
		for _, mention := range located {
			keys = append(keys, mention.IssueKey)
		}
		if !slices.Equal(keys, test.want) || calls != test.calls || (err != nil) != errors.Is(err, doctext.ErrNoAnswer) || (err == nil) != (test.want != nil) {
			t.Errorf("%s: the document holds %q after %d calls (%v), want %q after %d", test.name, keys, calls, err, test.want, test.calls)
		}
	}
}
'''
o = show(R, t).decode()
o = o.replace('\t"github.com/sjawhar/envoy/internal/dispatch/store"\n', '\t"github.com/sjawhar/envoy/internal/dispatch/doctext"\n\t"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"\n\t"github.com/sjawhar/envoy/internal/dispatch/model"\n\t"github.com/sjawhar/envoy/internal/dispatch/pmdoc"\n\t"github.com/sjawhar/envoy/internal/dispatch/store"\n', 1)
i = o.index('\nfunc TestMentionsStoreTheWholeIdOfAShortReference')
o = o[:i] + test + o[i:]
files = {r: new, t: o.encode()}
for q, v in files.items():
    d = subprocess.run(['gofmt', '-d'], input=v, capture_output=True)
    if d.stdout or d.stderr: sys.exit(q + '\n' + d.stdout.decode()[:1500] + d.stderr.decode())
C = commit(R, files, 'dispatch: the index of a document reads the answers in its text with the codec\n\nA document whose reader has a codec asks it which references stand in\ncode and which in the answer of a question. Without an answer the index\nstores nothing. Every caller reads documents with the Go code until it\ngives the reader a codec.')
print('references', C)
last = C
for name in ('excerpts', 'names', 'stored'):
    last = merge(up[name], last, f'Merge the branch below into the {name} (INFRA-8402)'); print(name, last)
L = open(S + '/lp.head').read().strip()
t2 = tree(last, {'.job.sh': show(L, '.job.sh').replace(b'echo "LOOP new tests"', b'echo "LOOP new tests"\ngo -C packages/envoy test -tags testhooks -count=1 ./internal/dispatch/refs -run "TheCodecFinds|ClientLeft|Resolve|ShortReference" 2>&1 | grep -v "^go: downloading" | cut -c1-900 | head -60')})
N = git('commit-tree', t2, '-p', L, '-p', last, data=('scratch: the references of a document through the codec' + TR).encode()).decode().strip()
open(S + '/lp.head', 'w').write(N); print('loop', N)
git('push', '-q', 'origin', f'{N}:refs/heads/legion/INFRA-8402.small-texts-loop')

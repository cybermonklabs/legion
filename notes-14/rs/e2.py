import os,re
R=os.environ['TMPDIR']+'/c/packages/envoy/'
def sub(path,pairs):
    s=open(R+path).read()
    for a,b,*n in pairs:
        c=s.count(a); want=n[0] if n else 1
        assert c==want,(path,a[:80],c)
        s=s.replace(a,b)
    open(R+path,'w').write(s)
I='	"github.com/sjawhar/envoy/internal/dispatch/doctext"\n'
T='	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"\n'
P='	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"\n'
sub('cmd/dispatch/load_card_corpus_test.go',[
('loadURL, doctext.Go(), &out','loadURL, cmp.Or(row.codec, doctext.Go()), &out'),
('''		{
			name: "a commit whose answer is an error"''','''		{
			name: "a version whose text the codec gives no answer for", project: "NOA", document: "8b0f2d4e-7c9a-4e3b-9d8f-0a2b4c6e8f97",
			steps: func(p, d string) []any { return plan(p, d, version(d, 1)) },
			codec: doctexttest.Failing(doctext.ErrNoAnswer),
			code:  1, says: []string{"version 1 of 8b0f2d4e-7c9a-4e3b-9d8f-0a2b4c6e8f97", "nothing of the plan is written"},
		},
		{
			name: "a commit whose answer is an error"'''),
(I,I+T)])
sub('going/eval/write_test.go',[('WriteSeed(ctx, database, seed)','WriteSeed(ctx, database, doctext.Go(), seed)',3),('WriteSeed(ctx, other, seed)','WriteSeed(ctx, other, doctext.Go(), seed)'),('	"github.com/sjawhar/envoy/internal/dispatch/events"\n',I+'	"github.com/sjawhar/envoy/internal/dispatch/events"\n')])
s=open(R+'going/eval/grade_test.go').read()
s=s.replace('WriteSeed(ctx, database, seed)','WriteSeed(ctx, database, doctext.Go(), seed)')
s=s.replace('if verdict := GradeEnd(seed, task, before, after, evalPerson); !verdict.Pass()','if verdict := gradeEnd(t, seed, task, before, after); !verdict.Pass()')
s=s.replace('verdict := GradeEnd(seed, task, before, after, evalPerson)','verdict := gradeEnd(t, seed, task, before, after)')
s=s.replace('withSuggestions(after,','withSuggestions(t.Context(), doctext.Go(), after,')
s=s.replace('blockPlaces(spec.Text,','blockPlaces(t.Context(), doctext.Go(), spec.Text,')
s=s.replace(P,I+T+P,1)
s=s.replace('''func exec(t *testing.T, database''','''func gradeEnd(t *testing.T, seed *Seed, task Task, before, after *Store) Verdict {
	t.Helper()
	verdict, err := GradeEnd(t.Context(), doctext.Go(), seed, task, before, after, evalPerson)
	if err != nil {
		t.Fatal(err)
	}
	return verdict
}

func exec(t *testing.T, database''',1)
assert 'GradeEnd(seed' not in s
i=s.index('	for _, row := range []struct{ name, block, holds, lacks string }{'); print(s[i:i+1500])
open(R+'going/eval/grade_test.go','w').write(s)

import os
R=os.environ['TMPDIR']+'/s18/'
def ed(p,*pairs):
    s=open(R+p).read()
    for a,b in pairs:
        assert s.count(a)==1,(p,a,s.count(a)); s=s.replace(a,b)
    open(R+p,'w').write(s)
D='packages/envoy/internal/dispatch/'
ed('packages/proof-editor/tests/small-text-readers.test.ts',
 ('  questions?: [string, string][];\n','  questions?: [string, string][];\n  answers?: string[];\n'),
 ('''function blockType(''','''const answersOf = (asks: readonly Found[]): string[] =>
  asks.flatMap(({ attributes }) =>
    Object.entries(attributes ?? {})
      .filter(([name]) => name === "selected" || name === "answer")
      .map(([, value]) => value)
  );

function blockType('''),
 ('''      questions: questionsOf(nodes),
''','''      questions: questionsOf(nodes),
      answers: answersOf(nodes.filter(isAsk)),
'''),
 ('''      questions: row.questions ?? [],
''','''      questions: row.questions ?? [],
      answers: (row.answers ?? []).map((answer) => answer.replaceAll("&#x22;", '"')),
'''),
 ('const OPENED_BY_THE_EDITOR:','const UNDER_A_DIRECTIVE_THAT_ONLY_THE_EDITOR_OPENS:'),
 ('      code: [...(OPENED_BY_THE_EDITOR[row.name] ?? row.code.map(code))],','      code: [...(UNDER_A_DIRECTIVE_THAT_ONLY_THE_EDITOR_OPENS[row.name] ?? row.code.map(code))],'))
ed(D+'itemblocks/small_text_cases_test.go',
 ('''		if errors.As(Check("body", c.Text), &held) {
			decision = [2]string{strconv.Itoa(held.Position), held.Type}
		}
''','''		if err := Check("body", c.Text); errors.As(err, &held) {
			decision = [2]string{strconv.Itoa(held.Position), held.Type}
		} else if err != nil {
			t.Errorf("%s: Check(%q) = %v, want no error but one for an ask block", c.Name, c.Text, err)
		}
'''))
ed(D+'text/BUILD.bazel',('# The tables that tests/small-text-readers.test.ts of //packages/proof-editor reads.\n',''))
ed(D+'text/smalltextcases/cases.go',
 ('''// text, so that the text splits into blocks at its blank lines. GoCopy is what the readers written in Go
// answer, which is the editor's reading but for the fields that the row's `go` names.
''','''// text, so that the text splits into blocks at its blank lines. The editor itself reads most of these
// texts, so only the readers written in Go are held to Refused and to the blocks of a refused text.
// GoCopy is what those readers answer, which is the editor's reading but for the fields that the row's
// `go` names.
'''))
p='packages/envoy/checks/subject-order/depguard.yml'
import re
s=open(R+p).read()
def res(m):
    ours,theirs=m.group(1),m.group(2)
    return ours
parts=re.findall(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',s,re.S)
print([(len(a),len(b)) for a,b in parts]); print(parts[0][0][-400:]); print('---'); print(parts[0][1][-400:])

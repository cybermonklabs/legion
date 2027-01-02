import os,sys,re
T=os.environ["TMPDIR"]
import json
for d in ("sh","pe","b3"):
    base=T+"/"+d+"/packages/envoy/internal/dispatch/"
    p=base+"text/testdata/cases/small-texts.json"
    if d=="b3": open(p,"w").write(open(T+"/sh/packages/envoy/internal/dispatch/text/testdata/cases/small-texts.json").read()); 
    else:
        s=open(p).read()
        for name in ("an ask with text after its options","an ask with a second list","an ask with a second list in a callout"):
            i=s.index('"name": "%s"'%name)
            a=s.rindex("  {",0,i); b=s.index("\n  }",i)
            row=json.loads(s[a:b]+"\n  }")
            if "go" in row: continue
            whole=row["text"].rstrip("\n")
            kind=row["decision"][1]
            go='{"why": "takes what follows the options of a question", "refused": false, "blocks": [["%s", %s]]}'%(kind,json.dumps(whole))
            s=s[:b]+',\n    "go": '+go+s[b:]
        open(p,"w").write(s)
    if d=="pe": continue
    p=base+"text/smalltextcases/cases.go"
    if not os.path.exists(p): print("no",p); continue
    s=open(p).read()
    if "GoRefuses" in s: continue
    def rep(a,b):
        global s
        assert s.count(a)==1,a
        s=s.replace(a,b)
    rep("""// text, so that the text splits into blocks at its blank lines. GoCopy is what the readers written in Go
// answer, which is the editor's reading but for the fields that the row's `go` names.
type Case struct {
	Name    string `json:"name"`
	Text    string `json:"text"`
	Refused bool   `json:"refused"`
	Reading
	Go     json.RawMessage `json:"go"`
	GoCopy Reading         `json:"-"`
}""","""// text, so that the text splits into blocks at its blank lines. GoCopy and GoRefuses are what the
// readers written in Go answer, which is the editor's answer but for the fields that the row's `go` names.
type Case struct {
	Name    string `json:"name"`
	Text    string `json:"text"`
	Refused bool   `json:"refused"`
	Reading
	Go        json.RawMessage `json:"go"`
	GoCopy    Reading         `json:"-"`
	GoRefuses bool            `json:"-"`
}""")
    rep("""			Why string `json:"why"`
			Reading
		}{Reading: goCopies[index].Reading}""","""			Why     string `json:"why"`
			Refused bool   `json:"refused"`
			Reading
		}{Refused: c.Refused, Reading: goCopies[index].Reading}""")
    rep("		c.GoCopy = differing.Reading\n","		c.GoCopy, c.GoRefuses = differing.Reading, differing.Refused\n")
    open(p,"w").write(s)
    p=base+"pmdoc/small_text_cases_test.go"
    s=open(p).read()
    s=s.replace("(err != nil) != c.Refused {","(err != nil) != c.GoRefuses {").replace("c.Name, c.Text, err, c.Refused)","c.Name, c.Text, err, c.GoRefuses)")
    assert s.count("GoRefuses")==2
    open(p,"w").write(s)

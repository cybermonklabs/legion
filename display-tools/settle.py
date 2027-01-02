# settle.py <trees.json of Go's answers as tree> : rows that the editor draws otherwise get go and why; run after `display-cases.ts --update`
import json,sys,os
now=sys.argv[1]; before=json.load(open(sys.argv[2])); rows=json.load(open(now))
differs=set(tuple(l[8:].rsplit(", ",1)) for l in open(sys.argv[3]).read().split("\n") if l.startswith("DIFFERS "))
NOTE="The Go copy refuses a footnote's definition at this place. Its parser reads such a definition otherwise than the page's editor does. The editor's code is the page's own reader."
TAB="CommonMark takes a tab as the end of a tag's name or as indentation. The Go copy's parser takes only a space here, so it reads these lines otherwise."
WHY={
 "a-link-defined-beside-a-wide-table-row":"Next to a refused block, the Go copy reads each block alone, so a link loses its definition. The editor's code reads the whole text and keeps the link.",
 "refused-block-between-two-good-ones":"The Go copy refuses a character reference in the language of a code block. The editor's code reads it as the page does.",
}
out=[]
for r,b in zip(rows,before):
    assert r["name"]==b["name"] and r["mode"]==b["mode"]
    if (r["name"],r["mode"]) in differs:
        r["go"]=b["tree"]
        n=r["name"]
        r["why"]=WHY.get(n) or (TAB if "tag" in n or "comment" in n else NOTE)
    out.append({k:r[k] for k in ["name","mode","markdown","repeat","tree","go","why"] if k in r})
open(now,"w").write("[\n"+",".join(json.dumps(r,ensure_ascii=False,separators=(",",":"))+"\n" for r in out)+"]\n")
print(len(out),"rows,",sum("go" in r for r in out),"differ,",sum("tree" not in r for r in out),"without a tree")
for w in (NOTE,TAB): print(sum(r.get("why")==w for r in out),[r["name"] for r in out if r.get("why")==w][:40])

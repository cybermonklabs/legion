# provoke.py <changes.ts> <leave|between> <out.ts>: a copy of the script that makes its own fault on purpose
# leave: as soon as a row has a new rank, the next change closes its neighbour, if the script lets it
# between: just before a new rank, a title change goes to the row that stands where the moved row will go
import sys
source,which,out=sys.argv[1:4]; s=open(source).read()
def swap(old,new):
    global s
    assert s.count(old)==1,(source,s.count(old),old); s=s.replace(old,new)
swap("const one = async (index: number) => {","let wished: string | undefined;\nconst one = async (index: number) => {")
swap('const row = kind === "parent" ? bare[0] : free[(index * 5) % free.length];',
     'const row = (wished === "third" ? free.at(-3) : free.find(({ key }) => key === wished)) ?? (kind === "parent" ? bare[0] : free[(index * 5) % free.length]);')
turn="    await one(second).catch("
if which=="leave":
    if "const beside = { after: others[place]!.key," in s: swap("const beside = { after: others[place]!.key,","const beside = { after: wished = others[place]!.key,")
    else: swap("{ rank: { after: others[place]!.key,","{ rank: { after: wished = others[place]!.key,")
    at=s.index(turn); end=s.index("\n",at)
    s=s[:end]+"\n    if (wished !== undefined) { await one(5).catch((error) => errors.push(`provoked ${String(error).slice(0, 200)}`)); wished = undefined; }"+s[end:]
elif which=="between":
    swap(turn,'    if (kinds[second % kinds.length] === "rank") { wished = "third"; await one(0).catch((error) => errors.push(`provoked ${String(error).slice(0, 200)}`)); wished = undefined; }\n'+turn)
else: sys.exit("leave or between")
open(out,"w").write(s)

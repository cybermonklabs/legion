import re,os,subprocess,sys
root='packages/envoy/'
mod='github.com/sjawhar/envoy/'
files=[f for f in subprocess.run(['git','diff','--name-only','--diff-filter=d','HEAD'],capture_output=True,text=True).stdout.split() if f.endswith('.go')]
defs={}
def names(d):
    if d in defs: return defs[d]
    out=set()
    if os.path.isdir(d):
        for f in os.listdir(d):
            if f.endswith('.go'):
                s=open(os.path.join(d,f)).read()
                out|=set(re.findall(r'^func (\w+)',s,re.M))|set(re.findall(r'^(?:type|var|const) (\w+)',s,re.M))
                for b in re.findall(r'^(?:var|const|type) \((.*?)^\)',s,re.M|re.S):
                    out|=set(re.findall(r'^\t(\w+)',b,re.M)); 
                    for l in re.findall(r'^\t(\w+(?:, \w+)+)',b,re.M): out|=set(l.split(', '))
                for l in re.findall(r'^(?:var|const) (\w+(?:, \w+)+)',s,re.M): out|=set(l.split(', '))
                out|=set(re.findall(r'^func \([^)]*\) (\w+)',s,re.M))
    defs[d]=out; return out
for f in files:
    s=open(f).read(); m=re.search(r'^import \((.*?)^\)',s,re.M|re.S)
    if not m: continue
    for alias,path in re.findall(r'^\t(?:(\w+) )?"([^"]+)"',m.group(1),re.M):
        if not path.startswith(mod): continue
        a=alias or path.split('/')[-1]; have=names(root+path[len(mod):])
        for n in sorted(set(re.findall(r'(?<![\w.])'+a+r'\.([A-Z]\w*)',s))):
            if n not in have: print(f.split('api/')[-1],a+'.'+n)
    d=os.path.dirname(f); own=names(d)
    for n in sorted(set(re.findall(r'(?<![\w.\"])([a-z]\w*)\(',re.sub(r'//.*|"(?:\\.|[^"\\])*"|`[^`]*`','',s)))):
        if n in own or n in {'func','len','cap','make','append','panic','new','min','max','copy','delete','close','string','int','int64','byte','any','error','if','for','switch','return','float64','clear','select','recover','uint64','int32','bool','range','case','go','defer','import','interface','struct','var','const','type','chan','map'}: continue
        if re.search(r'\b'+n+r'\b[^\n(]*:?=|\b'+n+r'\b (?:func|\*|\w)|\b'+n+r', |, '+n+r'\b',s): continue
        print(f.split('api/')[-1],'LOCAL',n)

import json,re,sys,glob
OPENS=re.compile(r'^[ \t]*(?:[-*+](?:[ \t]|$)|[0-9]{1,9}[.)](?:[ \t]|$)|#{1,6}(?:[ \t]|$)|>|```|~~~|:::|(?:[-*_][ \t]*){3,}$|\[[^\]]+\]:|<)')
for f in sys.argv[1:]:
    n=0
    for l in open(f):
        r=json.loads(l); a=r.get('answer') or {}
        for i,o in enumerate(r['ops']):
            w=o.get('with')
            if o['op']=='replace' and w and '\n' not in w and OPENS.match(w):
                n+=1
                if 'answers' in f or n<=14: print(r['name'],i,json.dumps({k:o.get(k) for k in('find','with')},ensure_ascii=False)[:150],'| refused '+json.loads(a['refusal'])[0]['message'][:170] if a.get('refusal') else '| '+str([b['type'] for b in a.get('blocks',[])])[:120])
    print('==',f,n)

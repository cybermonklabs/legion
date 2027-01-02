import json,sys
d=json.load(open(sys.argv[1]))
for name,e in d.items():
    m=e.get("median",{}); r=e.get("rows",{})
    print(f"{name:26} first {m['first']['before']}>{m['first']['after']}  all {m['all']['before']}>{m['all']['after']}  rows {r.get('before')}>{r.get('after')} same={r.get('same')} at={r.get('firstDifference')}  req {e.get('requests',{}).get('before')}>{e.get('requests',{}).get('after')} {e.get('requests',{}).get('routesAfter')}")
    if len(sys.argv)>2: print("   ",e['first'],e['all'])

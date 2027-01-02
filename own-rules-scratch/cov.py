exec(open('lost.py').read().split("if __name__=='__main__'")[0])
import sys
for k in ('docplaces','blockmatch','typedblocks','excerpt'):
    print('##',k)
    m=collections.defaultdict(list)
    for n in tests:
        if info[n][0]['goes'] and n not in SPECIAL: continue
        for u in info[n][0].get(k,()): m[u].append(n)
    for u,ns in sorted(m.items()): print(u,prod[u]['file'],len(ns),' '.join(ns[:2]))

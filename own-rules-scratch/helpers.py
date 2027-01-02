exec(open('decide.py').read().split("if __name__=='__main__'")[0])
users=collections.defaultdict(set)
for n in info:
    for h in info[n][2]:
        if h!=n: users[h].add(n)
H=collections.defaultdict(lambda:[set(),set()])
for n in keep:
    for h in info[n][2]:
        if h==n: continue
        g=set()
        for d in test.get(h,[]):
            g|={u for u in d['uses'] or [] if u in prod and prod[u]['kind']=='func' and dest[u].startswith('goes')}
        if g: H[h][0]|={n}; H[h][1]|=g
for h,(k,g) in sorted(H.items(), key=lambda x:test[x[0]][0]['file']):
    other=users[h]-keep
    print(test[h][0]['file'],h,'keep',len(k),'other',len(other),sorted(g), (' '.join(sorted(k)[:3]) if len(k)<4 else ''))

import json,sys
c=json.load(open(sys.argv[1]))
by={x['id']:x for x in c}
def root(x):
    while x.get('parent_id') or x.get('reply_to') or x.get('thread_id'):
        p=by.get(x.get('parent_id') or x.get('reply_to') or x.get('thread_id'))
        if p is None or p is x: break
        x=p
    return x['id']
n=int(sys.argv[3]); cut=int(sys.argv[4])
for t in sys.argv[2].split(','):
    r=[x for x in c if root(x).startswith(t)]
    print('=====',t,len(r))
    for x in sorted(r,key=lambda x:x['created_at'])[-n:]:
        o=x['author'].get('origin') or {}
        print('--',x['created_at'],x['id'],o.get('session_title','')[:40] or x['author'].get('id'));print((x.get('body') or x.get('markdown') or '')[:cut])

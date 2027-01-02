"""usage: python3 -I resolve.py <worktree>: resolves the two conflicts that the join with #11493's tables leaves."""
import re,sys
D=sys.argv[1]+'/packages/envoy/internal/'
def resolve(path,choose):
    s=open(D+path).read(); blocks=re.findall(r'(?ms)^<<<<<<<[^\n]*\n(.*?)^(?:\|\|\|\|\|\|\|[^\n]*\n.*?^)?=======\n(.*?)^>>>>>>>[^\n]*\n',s)
    assert len(blocks)==1,(path,len(blocks))
    s=re.sub(r'(?ms)^<<<<<<<[^\n]*\n.*?^>>>>>>>[^\n]*\n',lambda _:choose(blocks[0]),s); open(D+path,'w').write(s)
def types(b):
    pair=[x for x in b if 'AcceptedCommentDelivery' in x]; assert len(pair)==1
    a='reflect.TypeFor[model.Mention]())\n'; assert pair[0].count(a)==1
    return pair[0].replace(a,'reflect.TypeFor[model.Mention](),\n\t\treflect.TypeFor[displaymodel.AttemptItem](), reflect.TypeFor[displaymodel.MentionItem]())\n')
def members(b):
    pair=[x for x in b if 'none != `null`' in x]; assert len(pair)==1
    a='"session_id": none, '; assert pair[0].count(a)==1
    return pair[0].replace(a,a+'"agent": `null`, ')
resolve('dispatch/api/failure_reasons.go',types); resolve('frameprojects/cut.go',members); print('resolved')

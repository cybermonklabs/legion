import json,os,re,collections,sys
r=json.load(open(sys.argv[1]))["stream"]["requests"]
c=collections.Counter()
for x in r:
    path,_,q=x.split(" ",1)[1].partition("?"); path=re.sub(r"[A-Z]+-\d+","{key}",path)
    c[path+"?"+"&".join(dict.fromkeys(re.sub(r"=[^&]*","",q).split("&")))[:90]]+=1
print("starts",len(r)); [print(n,k) for k,n in c.most_common(20)]

import sys
n=sys.argv[1]; F="packages/envoy-client/src/host/session-mail-words.ts"
T={"no-limit":("const NAMED_MAX = 10;","const NAMED_MAX = 100;"),
 "twice":("  ...new Set(\n    topics.flatMap((topic) =>\n","  ...Array.from(\n    topics.flatMap((topic) =>\n"),
 "any-name":("/^[A-Za-z0-9-]+$/","/^[A-Za-z0-9_-]+$/"),
 "any-key":("ISSUE_KEY_PATTERN.test(token)",'token !== "ACME"'),
 "any-number":("/^\\d+$/.test(number)",'number !== ""'),
 "no-words":("${catchUpWords(reader.topics)}","")}
a,b=T[n]; s=open(F).read(); assert s.count(a)==1,n; open(F,"w").write(s.replace(a,b))

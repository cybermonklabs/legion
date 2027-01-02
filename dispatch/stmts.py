import re,collections,sys
pat=re.compile(r'gated_steps|GatedStep|design_gates|DesignGate|CheckedDesign|artifacts_role|artifacts set|into artifacts|\ba\.role\b|ArtifactRole|readmitted|ready_pending|pending_step|[tT]akeProjectHold|RetiredDecisions|decisions')
f=None;c=collections.defaultdict(lambda:[0,0,set()])
for l in open(sys.argv[1],errors='replace'):
    if l.startswith('diff --git'): f=l.split(' b/')[-1].strip(); continue
    if l[:3] in('+++','---'): continue
    if l[:1] in '+-' and pat.search(l):
        k=re.sub(r'\s+',' ',l[1:]).strip(); c[k][0 if l[0]=='-' else 1]+=1; c[k][2].add(f)
print('matching lines',len(c),'| not merely moved:')
for k,(a,b,s) in c.items():
    if a!=b: print(f'-{a} +{b}',sorted(s)[0].replace('packages/',''),'|',k[:230])

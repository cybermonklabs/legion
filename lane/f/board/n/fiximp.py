import re
T='packages/envoy/internal/dispatch/api/tests/'
def rm(f,*names):
    s=open(T+f).read(); m=re.search(r'^import \((.*?)^\)',s,re.S|re.M); b=m.group(1)
    for n in names:
        q=[l for l in b.split('\n') if re.match(r'\s*(?:%s\s+"|"(?:[^"]*/)?%s")'%(n,n),l)]
        assert len(q)==1,(f,n,q); b=b.replace(q[0]+'\n','',1)
    s=s[:m.start(1)]+b+s[m.end(1):]; open(T+f,'w').write(s)
def add(f,after,line):
    s=open(T+f).read(); assert s.count(after)==1,(f,after); s=s.replace(after,after+line,1); open(T+f,'w').write(s)
P='	"github.com/sjawhar/envoy/internal/'
rm('delivery/delivery_live_hub_read_test.go','json')
rm('legion/legion_board_telemetry_test.go','context','slices','sync','clocktest','api','apiaccess','storetest','testwait')
rm('legion/legion_board_tree_test.go','api','events','testcleanup')
rm('legion/legion_board_viewer_filter_test.go','clock','api','model')
rm('legion/legion_live_row_rules_test.go','json','slices','core')
add('delivery/delivery_live_hub_test.go',P+'dispatch/model"\n',P+'dispatch/store"\n')
add('legion/legion_issue_live_test.go',P+'dispatch/api/core"\n',P+'dispatch/events"\n')
s=open(T+'legion/legion_issue_live_test.go').read()
a=P+'dispatch/workflowstore"\n'; assert s.count(a)==1
s=s.replace(a,a+P+'testcleanup"\n'); open(T+'legion/legion_issue_live_test.go','w').write(s)

# node-edges.py <tree root>: ends the ask arms in refs/node_edges.go, which the view answers from the store alone, and the excuses for the dropped table
import os,re,sys
D=os.path.join(sys.argv[1],"packages/envoy/internal/dispatch/refs")
p=os.path.join(D,"node_edges.go"); t=open(p).read()
def cut(t,rx,new):
    u,n=re.subn(rx,lambda m:new,t,flags=re.S); assert n==1,(rx[:50],n); return u
t=cut(t,r'\tcase "from ask":\n.*?(?=\tcase "from comment":\n)',"")
t=cut(t,r"""g\.kind = 'anchored_to' and g\.from_kind in \('ask', 'comment'\)`""","""g.kind = 'anchored_to' and g.from_kind = 'comment'`""")
t=cut(t,r'\t\t\t// kept for one release: asks-arms\n\t\t\tanchoredEdges\("ask", "asks", "dispatch_ask_anchor_keys", address\),\n\t\t\tprojectedEdges\("asks", "ask", into\),\n',"")
assert "asks-arms" not in t and "ask_followers" not in t and '"asks"' not in t
open(p,"w").write(t)
p=os.path.join(D,"graph.go"); t=open(p).read()
t=cut(t,r"reads the links that the tables of comments, asks, documents and\n// components hold from those tables, by their keys, and the other links from graph_edges by\n// to_kind and to_id, which reach each arm's index\.\n",
 "reads the links that the tables of comments, blocks, documents and\n// components hold from those tables, by their keys, and the other links from graph_edges by\n// to_kind and to_id, which reach each arm's index.\n")
open(p,"w").write(t)
p=os.path.join(sys.argv[1],"packages/envoy/internal/dispatch/store/storetest/trigger_function_indexes_test.go"); L=open(p).read().splitlines(True)
K=[l for l in L if not l.startswith('\t{table: "merge_bot_tree_checks", ')]
assert len(L)-len(K)==2 and not any("merge_bot_tree_checks" in l for l in K); open(p,"w").write("".join(K))
print("node_edges.go, graph.go and trigger_function_indexes_test.go changed")

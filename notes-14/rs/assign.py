import json,os,re,sys,collections
T=os.environ['TMPDIR']
root=T+'/st/packages/envoy/internal/dispatch/doctext/callers/testdata/'
renamed={'LineFeeds','ParseTypedDirectiveOpen'}
p=json.load(open(root+'pmdoc.json'))
p['goes']=sorted(set(p['goes'])-renamed|{'UnderPaths'}); p['stays']=sorted(set(p['stays'])|renamed)
p['common']=['Error','Known','Size','Unwrap']
json.dump(p,open(root+'pmdoc.json','w'),indent='\t',ensure_ascii=False); open(root+'pmdoc.json','a').write('\n')
D='internal/dispatch/'
rules=[
 (r'cmd/dispatch-seed/|cmd/dispatch/load_card_corpus|going/eval/|loadtest/|.*/storetest/|.*/pmdoc/gen/','.','switch'),
 (r'.*/docs/edit_table_anchors\.go','.','switch'),
 (r'.*/docs/ask_inline_code\.go','.','switch'),
 (r'.*','pmdoc\.(ReadBody|WithOtherListMarker|FirstListMarker|ReadForDisplay|Display|ReadTaskForm|WithStandIn|Search|VersionBlockText)','display'),
 (D+r'itemblocks/|'+D+r'api/core/reply_blocks','.','small-texts'),
 (D+r'.*','pmdoc\.(QuestionBlocks|AnswerAttributeSpans)','small-texts'),
 (D+r'docs/(accept|reject|batch_tree|edit_previews|edit_preconditions|edit_refusals|edits)\.go','.','edits'),
 (D+r'docs/edit_batches\.go','.*(RefuseMisreadStored|MeasureRendering|TextReading)','edits'),
 (D+r'docs/tree\.go','pmdoc\.ParseFragment','edits'),
 (D+r'docs/(image_links_fit|upload_anchors|whole_text_writes)\.go','.','uploads'),
 (D+r'docs/(ask_block_text|ask_blocks|ask_option_keep|ask_option_merge)\.go|'+D+r'api/asks/','.','words'),
 (D+r'docs/|'+D+r'versions/|'+D+r'specform/|'+D+r'decisionread/|'+D+r'refs/blocks|'+D+r'api/issues/issue_as_of','.','reading'),
 (D+r'(api/core/checkkit|api/core/documentkit|api/core/reference_targets|api/documents/artifact_changes|api/graph/graphkit|refs/decision_nodes|checkapply)','.','words'),
]
inputs=[('pmdoc.ParseWritten','parseWrittenReplacing'),(None,'checkedInput'),(None,'writtenInput')]
out=collections.defaultdict(lambda: collections.defaultdict(lambda: collections.defaultdict(list)))
left=[]
for line in open(T+'/rs/calls.tsv'):
    f,fn,c=line.rstrip('\n').split('\t')
    if c[6:] in renamed: continue
    task=None
    if f.endswith('docs/tree.go') and fn in ('parseWrittenReplacing','checkedInput','writtenInput','renderedTree.readAs'): task='uploads'
    for a,b,t in rules:
        if task: break
        if re.match(a,f) and re.match(b,c): task=t
    if not task: left.append(line)
    else: out[task][f][fn].append(c)
os.makedirs(root+'calls',exist_ok=True)
for t,v in sorted(out.items()):
    json.dump(v,open(root+f'calls/{t}.json','w'),indent='\t',sort_keys=True,ensure_ascii=False); open(root+f'calls/{t}.json','a').write('\n')
    print(t,sum(len(c) for f in v.values() for c in f.values()),len(v))
print('left',''.join(left))

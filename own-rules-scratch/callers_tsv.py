import json,collections
out=json.load(open('rows.json'))
S=lambda s:set(s.split())
edits_switch=S('docs/edits.go docs/accept.go docs/reject.go docs/batch_tree.go docs/edit_refusals.go docs/edit_table_anchors.go docs/edit_preconditions.go')
opn=S('docs/rebuild.go docs/mutation.go docs/edit_batches.go docs/replica.go docs/tree.go docs/settlement.go docs/settlement_version.go docs/version_writes.go docs/whole_text_writes.go docs/preloaded_edit.go docs/livewrite.go docs/fold.go docs/ledger.go docs/ledger_texts.go')
stored=S('docs/task_progress.go docs/version_task_identities.go docs/window_source.go docs/closed_version_blocks.go docs/approval_carry.go docs/approval_carry_cases.go docs/growth.go specform/extract.go decisionread/decisions.go versions/task_runs.go versions/versions.go')
writer=S('docs/block_index_pass.go docs/render_stamp.go docs/storedorder.go docs/version_reads.go refs/blocks.go refs/blocks_respelled.go')
asks=S('docs/ask_block_text.go docs/ask_blocks.go docs/ask_option_keep.go docs/ask_option_merge.go')
checks=S('api/core/checkkit/results_check_words.go api/core/checkkit/results_rows.go api/core/checkkit/results_settled_check.go api/core/documentkit/coverage.go api/core/documentkit/results.go api/core/documentkit/write_advice.go api/core/reference_targets.go api/documents/artifact_changes.go api/graph/graphkit/block_footnotes.go api/graph/graphkit/duplicates.go api/issues/results/results_settled_check.go checkapply/verification.go refs/decision_nodes.go')
small=S('itemblocks/bounds.go itemblocks/split.go refs/question_blocks_cache.go refs/question_map.go refs/resolver.go refs/scope_questions.go')
GAP='GAP'
def task(n,f):
    if n=='LineFeeds': return 'deletion','the caller names lineending.ToLF; no owner needed'
    if n=='ParseTypedDirectiveOpen': return 'deletion','the caller names text.ParseDirectiveOpen; no owner needed'
    if n.startswith('PlainText'): return GAP,'two weights that the refusal and the help of PATCH /asks quote'
    if n=='UnchangedUploadedBlock': return GAP,'compares an uploaded block with the live one as the Go reader makes it'
    if n in('DisplaySearchSnippetJSON','DisplaySnippetJSON','SearchSnippet','SearchWindowChars'): return 'display-search-page',''
    if n in('DisplayExactUnder','DisplayJSONUnder') : return 'display-reads-reader',''
    if n=='SearchTextOutsideLinkAddresses': return 'display-search-others',''
    if n in('ReadBodyPartyReferences','ReadBodyReferences'): return 'display-writes-names',''
    if n in('WithOtherListMarker','FirstListMarker'): return 'display-writes-lists',''
    if n=='FragmentReadsAs': return 'reading-writer','KeepRespelled'
    if n=='CodeSpanPadded': return GAP,'reads code in a question by hand, with CodeSpans and WithoutBacktickEscapes'
    if n=='WithStandInDefinitions': return ('display-search-others' if 'excerpt' in f else 'display-reads-single'),'the plan keeps this function in Go, and the table says goes'
    if f=='docs/edit_previews.go': return ('reading-quotes','the finder takes a reader; the deletion then names docplaces') if n in('FindQuote','NewQuoteFinder') else ('edits-path','the two previews')
    if f=='docs/marks.go': return ('reading-quotes','the finder takes a reader; the deletion then names docplaces') if 'Quote' in n else ('edits-path','applySuggestion')
    if f=='docs/image_links_fit.go': return 'edits-path','fitWithoutImageLinks'
    if f in edits_switch:
        if n=='NewWriteBudget' and False: pass
        return 'edits-path','stays on the Go rules until the deletion (switch.json)'
    if f in asks: return 'reading-asks',''
    if f in checks: return 'reading-checks',''
    if f in writer: return 'reading-writer',''
    if f in stored: return 'reading-stored-texts',''
    if f=='docs/reference_excerpts.go': return 'reading-open',''
    if f in opn: return 'reading-open','Layout and RenderedDocument move into doctext at the deletion' if n.split('.')[0] in('Layout','RenderedDocument') else ''
    if f in small: return 'small-texts',''
    if f in('going/chips/chips.go','api/core/block_footnotes.go','api/graph/definitions.go','api/core/going_answer_tree.go','api/graph/graphkit/references.go','api/issues/issue_tree_text.go'): return 'display-reads-single',''
    if f=='api/graph/graph_excerpt_comments.go': return 'display-search-others',''
    if n=='SearchSource': return 'display-search-page',''
    if n=='Parse' and f=='api/core/reply_blocks.go': return 'small-texts',''
    if n=='CountTasksMarkdown': return GAP,'the tasks of a stored version; reading-stored-texts names docs/task_progress.go alone'
    if n.startswith(('QuoteFinder','NewQuoteFinder')) and 'testhooks' not in f: return GAP,'reads no quote as Markdown; has to name the finder of docplaces'
    if f.startswith('cmd/dispatch/load_card') or f.startswith('cmd/dispatch-seed') or f.startswith('going/eval') or 'testhooks' in f: return GAP,'a tool or a test hook, not the running server'
    return GAP,''
rows=[]
for n,k,d,fs in out:
    if 'CreateStaged' in n: continue
    for f,v in fs.items():
        s=f.replace('packages/envoy/','').replace('internal/dispatch/','')
        t,note=task(n,s)
        if t==GAP: t=('deletion' if 'QuoteFinder' in n and 'testhooks' not in s else 'uploads' if n=='UnchangedUploadedBlock' else 'reading-asks' if n=='CodeSpanPadded' or n.startswith('PlainText') else 'reading-stored-texts')
        rows.append((n,k,'go_copy_seams' if d=='docplaces' or n=='SearchSnippet' else 'goes' if d!='?' else 'goes (newer than the table)',f,','.join(x for x in v if x),t,note))
import sys
if __name__=='__main__':
    with open('own-rules-callers.tsv','w') as o:
        o.write('name\tkind\twhy it goes\tcalling file\tin\tplan task\tnote\n')
        for r in rows: o.write('\t'.join(('none' if x==GAP else x) for x in r)+'\n')
    c=collections.Counter(r[5] for r in rows); print(len(rows),c)
    if c[GAP]: sys.exit('calls with no task')
    for r in rows:
        if r[5]==GAP: print(r[0],r[3].replace('packages/envoy/internal/dispatch/',''),r[4],'|',r[6])

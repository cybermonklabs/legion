import re
A='internal/dispatch/api/'
def sub(f,pairs):
    s=open(f).read()
    for a,b in pairs:
        assert s.count(a)==1,(f,s.count(a),a[:100]); s=s.replace(a,b)
    open(f,'w').write(s)
H='func noAnswer(ctx context.Context, err error) bool {\n\treturn err != nil && (errors.Is(err, doctext.ErrNoAnswer) || ctx.Err() != nil)\n}\n\n'
I='if noAnswer(ctx, err) {'; U='if failed := doctext.Unanswered(ctx, err); failed != nil {'
def tail(old,new,ind='\t\t'): return (ind[:-1]+I+'\n'+ind+old, ind[:-1]+U+'\n'+ind+new)
sub(A+'core/checkkit/results_rows.go',[tail('return "", fmt.Errorf("read check %s in version %d of %s: %w", of.block, version, of.artifact, err)','return "", fmt.Errorf("read check %s in version %d of %s: %w", of.block, version, of.artifact, failed)')])
sub(A+'core/checkkit/results_settled_check.go',[(H,''),tail('return nil, indexed, err','return nil, indexed, failed')])
sub(A+'delivery/check_states_ci_marks.go',[('if errors.Is(err, doctext.ErrNoAnswer) || ctx.Err() != nil {\n\t\t\treturn nil, err','if failed := doctext.Unanswered(ctx, err); failed != nil {\n\t\t\treturn nil, failed')])
s=open(A+'graph/graphkit/block_footnotes.go').read()
t='\t\tif noAnswer(ctx, err) {\n\t\t\treturn nil, nil, docs.NoAnswer(artifactID, err)\n\t\t}\n'
assert s.count(t)==2; s=s.replace(t,'',1).replace(t,'\t\t'+U+'\n\t\t\treturn nil, nil, docs.NoAnswer(artifactID, failed)\n\t\t}\n'); assert s.count(H)==1; s=s.replace(H,'')
open(A+'graph/graphkit/block_footnotes.go','w').write(s)
sub(A+'graph/graphkit/definitions.go',[tail('return nil, docs.NoAnswer(subject.DocumentID, err)','return nil, docs.NoAnswer(subject.DocumentID, failed)')])
sub(A+'issues/issue_as_of.go',[tail('return nil, docs.NoAnswer(artifactID, err)','return nil, docs.NoAnswer(artifactID, failed)','\t\t\t')])
sub(A+'issues/parent_approval.go',[(H,''),tail('return parentApprovalContent{}, err','return parentApprovalContent{}, failed')])
sub(A+'issues/timeline_child_plan.go',[tail('return docs.NoAnswer(artifact, err)','return docs.NoAnswer(artifact, failed)','\t\t\t\t\t')])
sub(A+'issues/timeline_estimates.go',[tail('return nil, err','return nil, failed','\t\t\t')])
sub('internal/dispatch/docs/closed_version_blocks.go',[('if err != nil && (errors.Is(err, doctext.ErrNoAnswer) || ctx.Err() != nil) {\n\t\t\t\treturn nil, 0, err',U+'\n\t\t\t\treturn nil, 0, failed')])
sub('cmd/dispatch/load_card_corpus.go',[('if err != nil && (errors.Is(err, doctext.ErrNoAnswer) || ctx.Err() != nil) {\n\t\t\treturn fmt.Errorf("read the tasks of version %d: %w", number, err)',U+'\n\t\t\treturn fmt.Errorf("read the tasks of version %d: %w", number, failed)')])

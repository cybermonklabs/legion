def sub(p,*prs):
    s=open(p).read()
    for a,b in prs:
        assert s.count(a)==1,(p,s.count(a),a[:90]); s=s.replace(a,b)
    open(p,'w').write(s)
U='packages/envoy/.changes/unreleased/'
sub(U+'private-card-times-Changed-20261230-160000.yaml',('  A board that is open in a live view follows a change of visibility of each project that it shows a card of.\n',''))
sub(U+'private-project-board-Changed-20261230-101500.yaml',('  A board that is open in a live view when its project becomes private or public follows the change without a new subscription.\n',''),
 (' says, and a live view of it that another reader already has open gives its first picture at once, also just after the board changed.',' says.'))
sub(U+'legion-board-of-hidden-issues.yaml',('The Legion board (its two routes and its live view), ','The Legion board, '))
sub(U+'change-log-reader-Removed-20270101-070000.yaml',("An open Legion board follows the event log and the daemon's reports, and an issue's Legion view follows","An issue's open Legion view follows"),('The frames of both keep `seq`','Its frames keep `seq`'))

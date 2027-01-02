def probe(t,m):
    a=t.index('<<<<<<< '); b=t.index('=======\n',a)+8; c=t.index('>>>>>>> ',b); d=t.index('\n',c)+1
    first=t[b:c]; assert first.count('  type LegionBoardResponse,\n')==1
    t=t[:a]+first.replace('  type LegionBoardResponse,\n','')+t[d:]
    a=t.index('<<<<<<< '); b=t.index('=======\n',a)+8; c=t.index('>>>>>>> ',b); d=t.index('\n',c)+1
    t=t[:a]+t[d:]
    assert 'readUntilSilent' not in t and 'LegionBoardResponse' not in t and '<<<<<<<' not in t
    return t
SOLVE={'packages/dispatch/e2e/delivery-live-probe.ts':probe}

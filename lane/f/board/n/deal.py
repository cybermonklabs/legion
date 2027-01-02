def deal(t):
    def one(a,b):
        nonlocal t
        assert t.count(a)==1,(a,t.count(a)); t=t.replace(a,b)
    one('	"GET /api/v1/messages/{id}/history":       1,\n','	"GET /api/v1/messages/{id}/history":       2,\n')
    one('''// longest have their part in sightHeavyRows, which measured times decide; every other row gets one
// by its turn (sightTurns), so a new row needs no entry. Every row is in exactly one part, and the
''','''// longest have their part in sightHeavyRows, which measured times decide; every other row gets one
// by its turn (sightTurns), so a new row needs no entry. Part 2 has the fewest turns, so the table gives
// it a message's history, which the walk also reads as HIDDEN's own daemon: without such a row, a part
// fails. Every row is in exactly one part, and the
''')
    return t
EDIT={'packages/envoy/internal/dispatch/api/tests/sight/sight_walk_deal_test.go':deal}

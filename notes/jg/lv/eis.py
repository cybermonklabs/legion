"""usage: eis.py <commit>; the fill ends the steps of the tables that a running server drops; prints rows for edits.tsv"""
import subprocess,sys
G='/legion/repos/github.com/cybermonklabs/legion/.git'; D='/legion/scratch/tmp/fd/jg/lv/e/'; C=sys.argv[1]
S='packages/envoy/internal/dispatch/store/'
def show(p): return subprocess.run(['git','--git-dir='+G,'show',C+':'+p],capture_output=True,text=True,check=True).stdout
def put(p,pairs):
    s=show(p)
    for old,new in pairs:
        n=s.count(old); assert n==1,(p,n,old[:90]); s=s.replace(old,new)
    q=D+p.split('/')[-1]; open(q,'w').write(s); print(p+'\t'+q)
put(S+'key_fill.go',[
("""// the table left the key fill, its name is a view now, or a migration dropped it. It also takes the rows of such a table out
// of waits_for, because no batch walks over them again.
""","""// the table left the key fill, its name is a view now, or a migration or RetireSearchUpkeep dropped it. It also takes the
// rows of such a table out of waits_for, because no batch walks over them again.
"""),
("""			leaving = append(leaving, name)
		}
	}
	if len(leaving) == 0 {
		return nil
	}
""","""			leaving = append(leaving, name)
		}
	}
	var retired []string
	if err := s.Pool.QueryRow(ctx, `select array(select name from unnest($1::text[]) name where to_regclass('public.' || name) is null)`,
		retiredUpkeepTables(slices.Concat(retiredUpkeepSteps...))).Scan(&retired); err != nil {
		return fmt.Errorf("read which tables of the older search upkeep are gone: %w", err)
	}
	leaving = append(leaving, retired...)
	if len(leaving) == 0 {
		return nil
	}
""")])
put(S+'retired_upkeep_key_fill_hooks_test.go',[
("""			requireKeyFillEnds(t, store)
			retireAll(t, store)
		},
	} {
""","""			requireKeyFillEnds(t, store)
			retireAll(t, store)
		},
		"before a restore opens the steps again": func(t *testing.T, store *Store) {
			leaveOnlyTheirKeyFills(t, store)
			retireAll(t, store)
			switchExec(t, store.Pool, `update key_fills set next_block = 0, stale = 0, done_at = null where table_name = any($1)`, keyedUpkeepTables)
		},
	} {
""")])

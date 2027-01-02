D='/legion/scratch/tmp/fd/jg/'
def put(s,old,new):
    assert s.count(old)==1,(s.count(old),old[:80]); return s.replace(old,new)
s=open(D+'key_fill.go').read()
s=put(s,"""// the table left the key fill, or its name is a view now. It also takes""","""// the table left the key fill, its name is a view now, or a migration dropped it. It also takes""")
s=put(s,"""			leaving = append(leaving, name)
		}
	}
	if len(leaving) == 0 {
""","""			leaving = append(leaving, name)
		}
	}
	for name := range droppedTables {
		if _, walked := classes[name]; !walked {
			leaving = append(leaving, name)
		}
	}
	if len(leaving) == 0 {
""")
open(D+'x.key_fill.go','w').write(s)
r=open(D+'x.README.md').read()
r=put(r,"""and a row without a `done_at` keeps the fill from being done.
""","""and a row without a `done_at` keeps the fill from being done.
The table's entry moves from `RowSecurityClasses` to `droppedTables`, because the key fill ends the row of each table there again where a restore has opened it (`endStepsOfLeavingTables`).
""")
r=put(r,"""Once no such release can run, a migration deletes the row, because nothing would end it once a restore had opened it again.
""","""Until then the key fill ends the row again wherever a restore has opened it, because `droppedTables` names the table.
Once no such release can run, a migration deletes the row.
""")
open(D+'x.README.md','w').write(r)
S='packages/envoy/internal/dispatch/store/'
open(D+'edits7.tsv','w').write(f'{S}key_fill.go\t{D}x.key_fill.go\n{S}README.md\t{D}x.README.md\n')
open(D+'msg7','w').write('''End the key fill's row of a dropped table again after a restore

A restore can open every row of key_fills. The key fill ended such a row only for a table that is
marked as leaving, so the row of project_role_holder_marks stayed open and the fill never counted as
done. TestTheKeyFillEndsWhereverTheStepsOfItStand fails without this change, and covers it.

Omp-Session: 01a2cf7b-d505-7337-86ce-ffa575002d03
Legion-Role: implementer
''')

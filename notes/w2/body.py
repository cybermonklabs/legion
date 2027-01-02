p='/legion/scratch/tmp/fd/out/body_next.md'; s=open(p).read()
a=s.index('@@HEAD@@\n'); s=s.replace('@@HEAD@@\n','- **The released servers of Proven by at exactly this head:** their runs are of earlier commits with the same SQL. At this head `store_test` ran in whole, and `ci`.\n',1)
st=s.index('**No test has run outside CI at exactly this head.**'); en=s.index('| What | Commit | Result |')
s=s[:st]+'''`store_test` ran in whole at this head, `33b362e84d`, on the build cluster: all 30 parts pass. The other runs are at earlier commits of this change, with the same bytes in `20270101142003`, `142004` and `142006`.

'''+s[en:]
old=s[s.index('| `store_test`, 30 parts | `be9432cdf4`'):]; old=old[:old.index('\n')+1]
s=s.replace(old,'| `store_test`, 30 parts | `33b362e84d`, this head | pass. Runs `20270102T024153Z-33b362e84df4-d5ca` (29 parts) and `20270102T024421Z-33b362e84df4-b54e` (part 23 alone) |\n')
s=s.replace('**Merge order:** this change needs no other open one. #21087 takes the form of the lock from here.','**Merge order:** this change needs no other open one. @@LOCK@@ holds the lock form alone, for the changes that wait for it. The text is the same in both, so either can land first.')
open(p,'w').write(s); print(s.count('@@'))

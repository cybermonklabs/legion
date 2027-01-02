import re,sys,os
R='/legion/scratch/tmp/rec/claimsql/'
M='packages/envoy/internal/dispatch/store/migrations/'
fn=re.compile(r'(?ms)^create (?:or replace )?function public\.(\w+)\(.*?^(?:end )?\$\$;$')
def fns(s): return {m.group(1):m.group(0) for m in fn.finditer(s)}
old=fns(open(M+'20261229080704_pull_request_item_claims.up.sql').read())
new=fns(open(R+'claims.sql').read())
norm=lambda s:s.replace('create function','create or replace function')
changed=[n for n in new if n not in old or norm(old[n])!=norm(new[n])]
print('only old',set(old)-set(new),'only new',set(new)-set(old)); print('changed',changed)
carry=open(R+'carry.sql').read()
name='20270102112900_item_claims_without_the_delivery_record.up.sql'
head=f'''-- {name}: the claims of a pull request no longer read delivery_pull_requests.
--
-- No release from this one on writes that table, and a later one drops it. So what each of its rows names and cites goes to the
-- marks of the item first, in the form that a deleted row left them: from this commit on, every read of the claims counts the
-- marks, and the server settles them into the item. A row that is not known to hold all its words, or whose own words did not
-- choose its issue, leaves the item unread.
--
-- A server of the release before still writes the table, beside this release or after a roll back. So the table keeps its
-- three triggers, and their function writes the same marks for each row that is stored. It reads no other row of the table.
--
-- The lock holds back the writes of the table, so that no row is stored between the marks and the new function. Reads go on.
set local lock_timeout = '500ms';
lock table public.delivery_pull_requests in share row exclusive mode;

select public.maintain_pull_request_item_claims((
'''
body=re.sub(r'\n {8}',r'\n',carry)
body='\n'.join(('    '+l if l else l) for l in body.split('\n'))
out=head+body+'\n));\n\n'+'\n\n'.join(norm(new[n]) for n in changed)+'\n'
open(M+name,'w').write(out); print(len(out.splitlines()),'lines')

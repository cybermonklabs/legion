begin;
set local session_replication_role = replica;
select 'versions of the comment before: ' || count(*) from public.search_text_versions where kind = 'comment' and id = :'id';
update public.search_text_versions set body = 'zzchanged' where kind = 'comment' and id = :'id';
select 'body of comments changed: ' || count(*) from public.search_text_versions where kind = 'comment' and id = :'id' and body = 'zzchanged';
commit;

create role old_login login nosuperuser nocreatedb nocreaterole nobypassrls;
create role migration_login login nosuperuser nocreatedb nocreaterole nobypassrls;
create role serving_login login nosuperuser nocreatedb nocreaterole nobypassrls;
revoke create on schema public from public;
revoke all on all functions in schema public from public;
create role cipher_migrate nologin nosuperuser nocreatedb nocreaterole nobypassrls;
grant usage,create on schema public to cipher_migrate;
grant cipher_migrate to migration_login with inherit false,set true;
select format('alter table %I.%I owner to cipher_migrate',n.nspname,c.relname) from pg_class c join pg_namespace n on n.oid=c.relnamespace where n.nspname='public' and c.relkind in ('r','p','v','m','f') order by c.relname \gexec
select format('alter sequence %I.%I owner to cipher_migrate',n.nspname,c.relname) from pg_class c join pg_namespace n on n.oid=c.relnamespace where n.nspname='public' and c.relkind='S' order by c.relname \gexec
select format('alter function %s owner to cipher_migrate',p.oid::regprocedure) from pg_proc p where p.pronamespace='public'::regnamespace order by p.oid::regprocedure::text \gexec
create role cipher_serving nologin nosuperuser nocreatedb nocreaterole nobypassrls;
grant usage on schema public to cipher_serving;
grant cipher_serving to serving_login with inherit true,set false;

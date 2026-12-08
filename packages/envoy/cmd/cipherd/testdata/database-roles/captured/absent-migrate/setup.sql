create role old_login login nosuperuser nocreatedb nocreaterole nobypassrls;
create role migration_login login nosuperuser nocreatedb nocreaterole nobypassrls;
create role serving_login login nosuperuser nocreatedb nocreaterole nobypassrls;
revoke create on schema public from public;
revoke all on all functions in schema public from public;
create role cipher_serving nologin nosuperuser nocreatedb nocreaterole nobypassrls;
grant usage on schema public to cipher_serving;
grant cipher_serving to serving_login with inherit true,set false;

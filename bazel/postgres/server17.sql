create extension vector;
create role dispatch_test login createdb password 'ci';
create role dispatch_app nologin noinherit nobypassrls;
create role dispatch_row_limited nologin;
grant dispatch_app to dispatch_test with set true, inherit false;
grant pg_signal_backend to dispatch_test;
grant set on parameter deadlock_timeout to dispatch_test;
grant set on parameter session_replication_role to dispatch_test;
grant usage on schema pg_toast to dispatch_test;

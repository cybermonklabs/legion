create extension vector;
create role dispatch_test login createdb password 'ci';
grant pg_signal_backend to dispatch_test;
grant set on parameter deadlock_timeout to dispatch_test;
grant set on parameter session_replication_role to dispatch_test;
grant usage on schema pg_toast to dispatch_test;

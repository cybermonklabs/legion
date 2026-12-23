-- A nullable name does not rewrite existing people; it is filled on a later sign-in.
alter table people add column name text;

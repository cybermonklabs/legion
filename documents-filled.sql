-- documents-filled.sql: a copy of z_places.documents as it stood when words_filled was filled, for the writer of log-today.py table=filled. It runs before any trial changes a document again.
\set ON_ERROR_STOP on
set maintenance_work_mem = '2GB';
drop table if exists z_places.documents_filled;
create table z_places.documents_filled (like z_places.documents including all);
alter table z_places.documents_filled set (autovacuum_enabled = off);
insert into z_places.documents_filled select * from z_places.documents;
alter table z_places.documents_filled reset (autovacuum_enabled);
vacuum (analyze) z_places.documents_filled;
select 'THE COPY OF THE DOCUMENTS has' as what, count(*), 'documents, behind', count(*) filter (where words_version is distinct from number) from z_places.documents_filled;

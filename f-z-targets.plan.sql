/*
beside any commit: this only reads how many texts and documents of each kind the loader gave each search, as matches in its scope (1), other matches (2) and refused ones (3)
*/
\pset format unaligned
\pset tuples_only on
select 'GIVEN', grp, source, kind, what, count(*) from corpus.adds group by 2, 3, 4, 5 order by 2, 3, 4, 5;
\pset tuples_only off
select 'GIVEN' as done;

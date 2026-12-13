-- It carries no way back.
alter table claims add column failure text not null default '';

-- pgmigrate:supersedes 20991231235957_twobuild_superseded.up.sql sha256:633f1074b237a2c5b99167118ecacf8a3450ba0b54212a86b411726a1fb60ec9
create table twobuild_superseder (value text not null);
alter table projects drop column name;

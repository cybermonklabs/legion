-- pgmigrate:supersedes 20261222194901_new_issue_settings.up.sql sha256:56fcb98275dddd23637691e90e63416bd8428907539a83e6c16b15b419d3047c
create table supersede_settings (value text not null);
drop table if exists new_issue_settings;

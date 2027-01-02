-- Every stored count is of a person or a project, which the check before 0093 held it to.
alter table access_counts validate constraint access_counts_kind_check;

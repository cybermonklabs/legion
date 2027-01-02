-- Every count from before 0093 is of a person or a project, which the check of that time held it to. Since 0094
-- runs outside a transaction, 0093 is committed by now, and no write of a count waits for this read.
alter table access_counts validate constraint access_counts_kind_check;

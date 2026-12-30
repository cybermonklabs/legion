-- replaces: 20261128041128_issue_facts_plan_tuples.up.sql sha256:f05b7e32b2d3aa73f51658b3056f00460c474a0d91dd43e9aa76bd0b146a0f98
-- replaces: 20261128041128_issue_facts_plan_tuples.up.sql sha256:b96200cc773067389478804e78f824210deb621b57d8e7337de341feb0655c13
-- replaces: 20261128041128_issue_facts_plan_tuples.up.sql sha256:f5ea90eb2d421adf6c22d0fde28073bb32a789ee4e28090aa15a87ac03af1c5a
alter table issue_facts
  add column plan_tuples bigint not null default 0,
  add column run_tuples bigint not null default 0;

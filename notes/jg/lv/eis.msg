fix(dispatch): a restore's key fill ends the steps of tables that a server dropped (INFRA-10507)

RetireSearchUpkeep drops embedding_issue_sources and search_coverage_issues while the server runs and ends their steps.
The reset after a data-only restore opens the steps again, and then the fill stopped at the missing table with SQLSTATE
42P01. It now ends the step of each of these tables that is gone before its first step, as it does for a table that a
migration dropped.

Omp-Session: 01a2cf7b-d505-7337-86ce-ffa575002d03
Legion-Role: implementer

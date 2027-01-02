You are right. Fixed in `05e96d3b89`: the name counts in the current schema alone, as in `readStandingRelations`. The line above it stays as it was.

A new case drops a table named `triggers` beside `projects`, and the test accepts it. Without the schema in the query, the test refuses that case (`f78d6d80bc`, run `20270102T063628Z-f78d6d80bc10-d520`).

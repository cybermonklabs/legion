-- 20261129053411_pull_requests_open_on_base_lower.up.sql — the index the base push's lookup uses
-- now that it compares the repository name without case and under both names of a rename pair.
--
-- The base push's handler (workflow's basePush) reads the open pull requests recorded on one base
-- (record.Store.OpenPullRequestsOnBase). It compared `repo = $1`, exactly, while pull_requests.repo
-- keeps whatever spelling the fact that wrote the row carried, and a configured rename names one
-- repository under two names, the row keeping the old one until the daemon's rename pass writes the
-- new one over it. So it now writes `lower(repo) = any($1)` over both names, lower-cased, as the
-- other repository-keyed reads of pull_requests compare without case (20261102095707). lower(repo)
-- is not the expression 20261029120300's index holds, so that index no longer bounds the read: this
-- builds it again, under the same name, on the expression the read writes. The table holds one row
-- for each pull request the daemon recorded, so the build is short.
drop index pull_requests_open_on_base;
create index pull_requests_open_on_base on pull_requests (lower(repo), base) where state = 'open';

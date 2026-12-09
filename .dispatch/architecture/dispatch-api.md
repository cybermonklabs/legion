---
title: Dispatch API handlers
parent: dispatch-server
depends_on: [contracts, envoy-listener, dispatch-lib, dispatch-platform, dispatch-live, dispatch-projects, dispatch-identity, dispatch-github, dispatch-graph, dispatch-issues, dispatch-documents, dispatch-architecture, dispatch-priorities, dispatch-deploys, dispatch-legion, dispatch-asks, dispatch-posts, dispatch-checks, dispatch-agents, dispatch-search, dispatch-going, dispatch-usecases, dispatch-model]
paths: [packages/envoy/internal/dispatch/api, packages/envoy/internal/dispatch/openapifiles, packages/envoy/internal/dispatch/reviewer]
---

The authenticated, read-only `/api/v2/merge-bot/staging` and
`/api/v2/merge-bot/tree-checks` routes declare the repository and UTC-day query.
Both answer 501 while their report handlers are unimplemented; the OpenAPI entries
describe that response.

`NewMergeBotTeller` uses the API's issue-comment writer to report a pull request's
departure from a staging. It locks the issue owner and inserts the
`merge_bot_tells` record before queueing the system actor's comment. The comment,
its graph node and event, and the record's comment id commit together; a failure
leaves the departure untold. The record's repository, pull-request number, head
and staging key prevent duplicate comments across steps and pods. A departure
without an issue records a null comment id and writes no comment.

Each comment gives the reason and run and failed test, or the conflicting files
when no commit was built. It includes no issue key or delivery rank. A staging
whose recorded group used stage mode adds a notice that GitHub's merge queue
still merges pull requests.

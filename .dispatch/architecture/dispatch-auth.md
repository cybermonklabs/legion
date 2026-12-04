---
title: Dispatch identity and GitHub App client
parent: dispatch-server
depends_on: {dispatch-api: build, dispatch-architecture: build, dispatch-text: build}
paths: [packages/envoy/internal/dispatch/auth, packages/envoy/internal/dispatch/githubapp, packages/envoy/internal/dispatch/githubreads, packages/envoy/internal/dispatch/githubapi]
---
`auth` holds the browser session cookies, the parsing of the sign-in callback, the interface of the people store and the credentials of the GitHub App. `githubapp` is the GitHub App client: it mints the installation tokens and makes the calls of Dispatch to GitHub as the App. `githubapi` is the GitHub proxy of the web app. It reads pull requests, issues, check runs and workflow runs as the App installation, and it keeps each answer for a short time for all readers. `githubreads` is the record of each GitHub read that Dispatch makes under a lease, which `GET /healthz` reports as `github`.

---
title: Dispatch sign-in
parent: dispatch-identity
depends_on: [dispatch-api, dispatch-architecture, dispatch-text]
paths: [packages/envoy/internal/dispatch/auth]
---
Browser session cookies, the sign-in callback's parsing and the people store's interface (`auth`).
People sign in with Google through the shared sign-in pool: the authorization code flow is `internal/oidc` (`envoy-listener`) and the membership check that names a person by email is `identity` (`dispatch-identity`).
The GitHub App client `githubapp` (`dispatch-github`) takes the App's credentials from `auth` (`auth.AppConfig`).

# Verified test-identity claims: dev OIDC and signed IAP

Every file here is **runtime-generated**: a throwaway loopback issuer or a throwaway ES256 key minted it, and existing code at `09ca0778c26b48b4c36654b8e504625e829d35dd` verified it.
None is a live Google, IAP, Cognito or GitHub response, and none came from a real person.

The capture ran in a remote build job, not on a workstation.
It built `packages/envoy/cmd/dev-oidc-issuer` from that commit and signed in through its real code flow.
Each ID token was verified twice: through Dispatch's own code flow (`oidc.NewCodeFlow(...)`, `AuthURL` and `Exchange`), and at the token endpoint with `oidc.New(...).VerifyClaims`.
Each IAP assertion was verified by `oidc.NewIAPVerifierOn` against a loopback key set, which stands where `cmd/dispatchd`'s IAP boot sets `bootConfig.IAPKeySetURL`.
The job's secret scan tracked 32 sensitive values and found none in any output: no token, code, client secret or private key is kept here.

| File | What it records |
| --- | --- |
| `dev-oidc-id-token.default-person.runtime-verified.json` | `--sign-in-as` with no queued claims: the subject is the email |
| `dev-oidc-id-token.reused-email-new-subject.runtime-verified.json` | the same email queued at `POST /_dev/sign-in-as` with another subject; `e2e/verified-identity.ts` reads its `queued_sign_in.body` as the shape of every verified person |
| `dev-oidc-id-token.reused-email-other-issuer.runtime-verified.json` | the same email and subject from another issuer |
| `dev-oidc-refusals.runtime-verified.json` | the refusals of another issuer's ID token, a token for another client, a code exchanged with another client secret, and a code-flow exchange with another nonce |
| `iap-assertion.google-account.runtime-verified.json` | a signed assertion of a Google account (`accounts.google.com:` subject) |
| `iap-assertion.external-identity.runtime-verified.json` | a signed assertion of an external identity |
| `iap-assertion.reused-email-new-subject.runtime-verified.json` | the same email under another subject |
| `iap-refusals.runtime-verified.json` | the refusals of a signature by another key under IAP's key id, a wrong issuer, a wrong audience, an assertion expired or issued ahead past the skew, an RS256 key the set publishes, and an assertion with no `iat` |

The issuer addresses, audiences and project numbers are the loopback and made-up values of that run.
The rows sign people in with keys made at run time (`e2e/iap-fixture-proxy.ts`, the issuer the harness starts), never with a key from a file.

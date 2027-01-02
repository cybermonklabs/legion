# Verified test-identity claims: dev OIDC

Every file here is **runtime-generated**: a throwaway loopback issuer minted it, and existing code at `09ca0778c26b48b4c36654b8e504625e829d35dd` verified it.
None is a live Google, Cognito or GitHub response, and none came from a real person.

The capture ran in a remote build job, not on a workstation.
It built `packages/envoy/cmd/dev-oidc-issuer` from that commit and signed in through its real code flow.
Each ID token was verified twice: through Dispatch's own code flow (`oidc.NewCodeFlow(...)`, `AuthURL` and `Exchange`), and at the token endpoint with `oidc.New(...).VerifyClaims`.
The job's secret scan tracked 32 sensitive values and found none in any output: no token, code, client secret or private key is kept here.

| File | What it records |
| --- | --- |
| `dev-oidc-id-token.default-person.runtime-verified.json` | `--sign-in-as` with no queued claims: the subject is the email |
| `dev-oidc-id-token.reused-email-new-subject.runtime-verified.json` | the same email queued at `POST /_dev/sign-in-as` with another subject; `e2e/verified-identity.ts` reads its `queued_sign_in.body` as the shape of every verified person |
| `dev-oidc-id-token.reused-email-other-issuer.runtime-verified.json` | the same email and subject from another issuer |
| `dev-oidc-refusals.runtime-verified.json` | the refusals of another issuer's ID token, a token for another client, a code exchanged with another client secret, and a code-flow exchange with another nonce |

The issuer addresses, audiences and project numbers are the loopback and made-up values of that run.
The rows sign people in with keys made at run time at the issuer the harness starts, never with a key from a file.

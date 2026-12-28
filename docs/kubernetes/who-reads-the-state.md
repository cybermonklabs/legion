# Who reads the state

`GET /legion/v1/state`, its observed view (`?view=observed`) and `GET /legion/v1/issues/{key}/record` require a credential of the daemon.
The daemon rejects other credentials with `403 Invalid state read credential` before it reads the state.
Each daemon serves one project, so a credential of it reads that project's state and no other.
Three credentials are admitted:

- the operator's bearer, the value of `operator_token_file`, which `legion state` and `legion controller start` present (`legion state --operator-token-file <file>`, else the `operator_token_file` of the `legion.yaml` it reads);

- the read-only bearer of `state_token_file`, which Dispatch's whole read presents and which opens no other route;

- the secret a registration of the daemon issued, as the bearer, with the claim it was issued for in the `Legion-Claim` header:
  a role's own claim token, or the project's controller token for the controller.
  A role's `legion` tool presents its own on `read_record` and on the record read before each `handoff_complete`, and the controller's on `read_state`; a secret a later registration replaced is refused.

The contract a caller states still chooses the shape it is served, never whether it is served; a caller that states none is served the daemon's own.

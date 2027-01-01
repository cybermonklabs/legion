package api

// 20270101100800 agent-proof: `POST /legion/v1/plans/register`, `POST /legion/v1/tasks/take`,
// `POST /legion/v1/roots/close`, `GET /legion/v1/state` and `GET /legion/v1/issues/{key}/record` take the
// header `DPoP` in place of the credential that they have today. It is a DPoP proof (RFC 9449) for the
// method and this daemon's URL, with no access token, signed with the key that the agent's launcher made
// for its process. The first answer to a client is `401 USE_DPOP_NONCE` with this daemon process's nonce
// in the header `DPoP-Nonce`, and the client signs the request again with it. The daemon finds the one
// claim whose present process named that key. On the three writes the body then names no `grantId`, and the
// daemon mints the grant itself. It refuses `403 AGENT_PROOF_REFUSED` a proof of another method or URL,
// one that was used before, and one dated more than a minute from the daemon's clock; `403
// AGENT_KEY_UNKNOWN` a key that no running agent holds; `409 AGENT_KEY_AMBIGUOUS` a key that two hold;
// `403 AGENT_NOT_REGISTERED` an agent whose session is not registered; and on the three writes `403
// ARCHITECT_REQUIRED` another role. Without the header each route answers as before. A daemon below this
// entry reads no proof: it answers `400 MISSING_FIELD` on the three writes and `403` without a code on the
// two reads. Why: an agent that runs commands in place of a plugin holds no secret of its claim.
const agentProofContract = 20270101100800

func init() {
	registerEntry(contractEntry{id: agentProofContract, slug: "agent-proof"})
}

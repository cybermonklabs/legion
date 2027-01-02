package api

// 20270101061035 controller-state-login: the reads of the state (GET /legion/v1/state, its observed view and GET
// /legion/v1/issues/{key}/record) also take the secret that the project's controller was started with, as the
// bearer, with the controller's token in `Legion-Claim`. It is the secret that POST /legion/v1/grants takes since
// 20261230142429, and it ends with the same later start. Until now they took of a controller only the secret of its
// registration, which the program of the session holds and a command in its shell does not. A daemon below this entry
// answers such a read 403. No field, key or route moves.
const controllerStateLoginContract = 20270101061035

func init() {
	registerEntry(contractEntry{id: controllerStateLoginContract, slug: "controller-state-login"})
}

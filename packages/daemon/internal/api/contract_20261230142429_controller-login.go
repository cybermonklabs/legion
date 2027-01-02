package api

// 20261230142429 controller-login: POST /legion/v1/grants takes the field `secret` alone. It is the secret
// that the project's controller was started with: the capability that `legion controller start` puts in the
// file LEGION_CONTROLLER_SECRET_FILE, or the boot token of a controller that the daemon launches, in
// LEGION_BOOT_TOKEN_FILE. The answer is the controller's grant, in the shape that the route has; it lives
// 60 seconds. A later start of the controller replaces the secret. The grants of the earlier one end at
// once after `legion controller start`, and at the registration of a controller that the daemon launches. A
// secret that is not the present one gets INVALID_CONTROLLER_CAPABILITY (403). A daemon below this entry
// answers MISSING_FIELD (400) and names `sessionId`. No field, key or route moves.
const controllerLoginContract = 20261230142429

func init() {
	registerEntry(contractEntry{id: controllerLoginContract, slug: "controller-login"})
}

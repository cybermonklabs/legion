package access

const ControllerRuleText = " Where the project's daemon runs under dispatch_token_broker with controller_p0 on, which binds the controller for P0 and settings writes, " +
	"the project's registered Legion controller writes it without the settings scope, on a " +
	"broker credential that proves the controller's session, for its own project alone; a controller replaced " +
	"or cleared before the write commits is refused 403 OAUTH_SCOPE_REQUIRED and nothing is written."

package launcher

const (
	RoleLauncherDir     = "launcher"
	RoleGHDir           = "gh"
	RolePrivateDir      = "private"
	RoleStateDir        = "state"
	RoleAgentSecretsDir = "agent-secrets"
	RoleHomesDir        = ".homes"
	RoleConfigHomeDir   = "config"
	LauncherTokenFile   = "LAUNCHER_TOKEN"
)

const (
	SessionWriterDirName   = "session-writer"
	SessionWriterTokenFile = "token"
)

const (
	FixedRoot     = "/var/run/legion"
	Home          = "/home/legion"
	HomeMountsDir = FixedRoot + "/home"
	ConfigHomeDir = ".config"
	RoleTestPGLog = "testpg.log"
)

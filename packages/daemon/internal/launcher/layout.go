package launcher

const (
	RoleLauncherDir     = "launcher"
	RoleGHDir           = "gh"
	RolePrivateDir      = "private"
	RoleStateDir        = "state"
	RoleAgentSecretsDir = "agent-secrets"
	RoleBrokerKeysDir   = ".broker-keys"
	RoleHomesDir        = ".homes"
	RoleCredentialsDir  = ".credentials"
	RoleConfigHomeDir   = "config"
	LauncherTokenFile   = "LAUNCHER_TOKEN"
)

const (
	SessionWriterDirName     = "session-writer"
	SessionWriterTokenFile   = "token"
	AgentSecretsTokenDir     = FixedRoot + "/agent-secrets-token"
	AgentSecretsTokenFile    = "token"
	AgentSecretsExchangeDir  = FixedRoot + "/agent-secrets-exchange"
	AgentSecretsExchangeFile = "token"
)

const (
	FixedRoot         = "/var/run/legion"
	Home              = "/home/legion"
	HomeMountsDir     = FixedRoot + "/home"
	ConfigHomeDir     = ".config"
	RoleTestPGLog     = "testpg.log"
	RoleTempDir       = VolumeRoot + "/.role-tmp"
	RoleHomeLayersDir = VolumeRoot + "/.role-homes"
)

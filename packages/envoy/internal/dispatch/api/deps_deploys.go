package api

type deploysDeps struct {
	DeployRecorderRows   DeployRecorderRows
	DeployRecorderOrigin int64
}

type DeploysDepsInput struct {
	DeployRecorderRows   DeployRecorderRows
	DeployRecorderOrigin int64
}

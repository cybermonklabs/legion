package core

import "time"

// AWSRoleTokenSeconds is the DurationSeconds that `envoy-infra aws-role-token` asks AWS Security
// Token Service (STS) for, and the only sts:DurationSeconds that the role-token IAM policy admits:
// 3,600 seconds, the longest STS gives. A token's writer replaces it well before it expires, and a
// service's keeper needs ten minutes of it left to log in with it (natscred.ServiceRenewBefore).
const AWSRoleTokenSeconds = 3600

// AWSRoleTokenLifetime is AWSRoleTokenSeconds as a duration.
const AWSRoleTokenLifetime = AWSRoleTokenSeconds * time.Second

// AWSRoleTokenSigningAlgorithm is the signing algorithm of every AWS role token, as the request
// names it and as the role-token IAM policy requires it.
const AWSRoleTokenSigningAlgorithm = "RS256"

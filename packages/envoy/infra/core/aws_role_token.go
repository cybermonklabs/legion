package core

import "time"

// AWSRoleTokenSeconds is the upper bound on sts:DurationSeconds in the role-token IAM policy.
// The `envoy-infra aws-role-token` command requests up to 3,600 seconds from AWS Security Token
// Service (STS), with a shorter duration when the current role session cannot cover the full hour.
// A token's writer replaces it well before it expires, and a service's keeper needs ten minutes
// of it left to log in with it (natscred.ServiceRenewBefore).
const AWSRoleTokenSeconds = 3600

// AWSRoleTokenLifetime is AWSRoleTokenSeconds as a duration.
const AWSRoleTokenLifetime = AWSRoleTokenSeconds * time.Second

// AWSRoleTokenSigningAlgorithm is the signing algorithm of every AWS role token, as the request
// names it and as the role-token IAM policy requires it.
const AWSRoleTokenSigningAlgorithm = "RS256"

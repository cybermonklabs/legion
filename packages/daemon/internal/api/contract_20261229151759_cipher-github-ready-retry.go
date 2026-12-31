package api

// 20261229151759 cipher-github-ready-retry: POST /legion/v1/claims/ready can return HTTP 503
// with Retry-After while Cipher authorization for the controller's GitHub session is unavailable.
// The controller retries with the same claim and session because registration has not completed.
const cipherGithubReadyRetryContract = 20261229151759

func init() {
	registerEntry(contractEntry{id: cipherGithubReadyRetryContract, slug: "cipher-github-ready-retry"})
}

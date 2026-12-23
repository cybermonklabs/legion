package secrets

// MintAttemptTimeoutForTest is the timeout each attempt of a mint call runs under, which a retry
// must have left after its wait (retryFits). It exists in tests alone.
const MintAttemptTimeoutForTest = mintAttemptTimeout

package secrets

// MintAttemptTimeoutForTest is the timeout each attempt of a mint call runs under, which a retry
// must have left after its wait (serverwait.Waitable in mintRetry.again). It exists in tests alone.
const MintAttemptTimeoutForTest = mintAttemptTimeout

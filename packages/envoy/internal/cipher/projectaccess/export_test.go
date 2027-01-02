package projectaccess

func SetJoined(c *Client, joined func()) { c.joined = joined }

const FailureTTL = failureTTL

const MaxCached = maxCached

const LoginTellAgain = loginTellAgain

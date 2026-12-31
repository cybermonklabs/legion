package projectaccess

func SetJoined(c *Client, joined func()) { c.joined = joined }

var KeptKindWithMaxAge = (*Client).keptKind

const FailureTTL = failureTTL

const MaxCached = maxCached

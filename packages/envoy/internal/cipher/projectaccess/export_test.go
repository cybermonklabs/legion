package projectaccess

func SetJoined(c *Client, joined func()) { c.joined = joined }

func SetFault(c *Client, fault string) { c.fault = fault }

const FailureTTL = failureTTL

const MaxCached = maxCached

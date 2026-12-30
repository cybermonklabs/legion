package consumernames

const IntakeConsumersTable = "intake_consumers"

const pgSentinelPrefix = "envoy.sentinel/"

func PGSentinelKey(family string) string { return pgSentinelPrefix + family }

func PGKey(family, logical string) string { return family + "/" + logical }

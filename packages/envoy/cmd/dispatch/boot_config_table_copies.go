package main

type tableCopiesBootConfig struct {
	TableCopiesOff bool
}

func collectBootTableCopies(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.TableCopiesOff, err = fillOff(env, "DISPATCH_TABLE_COPIES")
	problems.invalid("DISPATCH_TABLE_COPIES", err)
	return boot
}

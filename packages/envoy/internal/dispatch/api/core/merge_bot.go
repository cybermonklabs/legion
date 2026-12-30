package core

type MergeBotRecords interface {
	MergeBotShadowReads
	MergeBotStagingReads
	MergeBotTreeCheckReads
	mergeBotJournalReads
	mergeBotFirstReadinessReads
}

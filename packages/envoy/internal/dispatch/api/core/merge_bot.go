package core

type MergeBotRecords interface {
	MergeBotShadowReads
	MergeBotStagingReads
	MergeBotTreeCheckReads
	MergeBotJournalReads
	mergeBotFirstReadinessReads
}

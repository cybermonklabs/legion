package record

// JudgedTables is judgedTables for the external test package, which runs an admission judgement
// (internal/blockers imports this package, so only record_test can call one) and holds its reads to
// the list (TestAnAdmissionJudgementReadsOnlyTheJudgedTables).
var JudgedTables = judgedTables

// SeedAt is seedAt for the tests of the external test package (record_test), which read the state
// route's projection over the record and so cannot live in this package.
var SeedAt = seedAt

package corerun

const barrierCensus = `
internal/corerun/apply.go Runner.ApplyJudged store.TransactScoped(treelock.Exclusive())
internal/corerun/apply.go Runner.DeliverPoint store.TransactScoped(treelock.Exclusive())
`

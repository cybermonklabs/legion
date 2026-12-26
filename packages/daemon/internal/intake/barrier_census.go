package intake

const barrierCensus = `
internal/intake/facts.go applyFactAttempt store.TransactScoped(treelock.Exclusive())
internal/intake/facts.go recordDuplicate store.TransactScoped(treelock.Exclusive())
`

package pause

const barrierCensus = `
internal/pause/pause.go Service.Pause store.TransactScoped(treelock.Exclusive())
internal/pause/pause.go Service.Resume store.TransactScoped(treelock.Exclusive())
`

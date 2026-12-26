package api

const barrierCensus = `
internal/api/pod_release.go server.confirmPodRelease store.TransactScoped(treelock.Exclusive())
`

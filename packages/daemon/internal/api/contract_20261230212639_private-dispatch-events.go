package api

// 20261230212639 private-dispatch-events: no route and no field changes. The plugins of this
// contract show an agent the Dispatch events of a private project that it follows, which arrive
// under `private.<PROJECT>.` and which the plugins before it acknowledge unseen. A role that starts
// again with an older contract installs its plugins anew, so this entry brings them to a pod that
// is there already.
const privateDispatchEventsContract = 20261230212639

func init() {
	registerEntry(contractEntry{id: privateDispatchEventsContract, slug: "private-dispatch-events"})
}

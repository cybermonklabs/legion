package api

// 20261225205016 pod-hold-removed: the state's issues lose `podHold`. That key carried the standing
// hold of an issue's pod, which only the minute pod pass wrote, and this release runs no such pass:
// the pod of a child that left the workflow goes with that child's own close. No answer gains a key,
// and no other key changes. A caller of any contract is served every issue without `podHold`, so
// contract 246's narrowing of it (`withoutPodHold`) is gone with the key. The daemon keeps no pod
// hold: the store's reads and writes of `pod_holds` are deleted, and each project's boot deletes
// its own rows there (`Store.RetireAtBoot`), which no reader of this release could end. The table
// stays for the other projects of the database, whose older daemons still read it.
const podHoldRemovedContract = 20261225205016

func init() {
	registerEntry(contractEntry{id: podHoldRemovedContract, slug: "pod-hold-removed"})
}

package api

// 20261231125813 pause-held-native-starts: the project pause view includes native task starts
// among its held rows, with the existing row fields and supervise kind.
// The project resume response counts those rows among the work the pause released.
const pauseHeldNativeStartsContract = 20261231125813

func init() {
	registerEntry(contractEntry{id: pauseHeldNativeStartsContract, slug: "pause-held-native-starts"})
}

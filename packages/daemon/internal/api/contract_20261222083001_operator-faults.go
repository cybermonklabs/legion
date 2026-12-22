package api

// 20261222083001 operator-faults: the full state lists the project's 100 latest operator faults,
// with the evidence that explains each fault. The list is empty, not null, when no faults stand.
// A caller below this entry does not receive the key. The operator reads the complete history
// with GET /legion/v1/operator/faults, optionally with a positive duration in `since`.
const operatorFaultsContract = 20261222083001

func init() {
	registerEntry(contractEntry{id: operatorFaultsContract, slug: "operator-faults", bands: []stateNarrowing{
		{contract: operatorFaultsContract, state: withoutOperatorFaults, dropped: "operatorFaults"},
	}})
}

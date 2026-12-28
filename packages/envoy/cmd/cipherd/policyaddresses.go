package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/redact"
)

const policyAddressesCommand = "policy-addresses"

const (
	policyAddressesJSONFlag        = "json"
	policyAddressesPreparedForFlag = "prepared-for"
	policyAddressesServedFlag      = "served"
	policyAddressesRetireFlag      = "retire"
)

const policyAddressesForm = policyAddressesCommand + " [[--" + policyAddressesJSONFlag + "] [--" + policyAddressesPreparedForFlag + " <request file> | --" +
	policyAddressesServedFlag + " <request file>] | --" + policyAddressesRetireFlag + " <address>]"

const policyAddressesUsage = "broker: usage: broker " + policyAddressesForm + ", the address as " + policyAddressesCommand +
	" prints it, the request file holding the activation request the apply rendered, and nothing else"

const policyInventoryVersion = 1

type policyInventory struct {
	IdentityVersion int                      `json:"identity_version"`
	ReadAt          string                   `json:"read_at"`
	Covered         policyInventoryCover     `json:"covered"`
	Addresses       []policyInventoryAddress `json:"addresses"`
	Ended           []policyInventoryEnd     `json:"ended"`
	RequestID       *string                  `json:"request_id,omitzero"`
	Prepared        *bool                    `json:"prepared,omitzero"`
	Served          *bool                    `json:"served,omitzero"`
	Waiting         []string                 `json:"waiting,omitzero"`
}

// policyInventoryCover is the time, on the database's clock, over which ended names every process that
// ended. From is empty where nothing shows that it does.
type policyInventoryCover struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type policyInventoryEnd struct {
	Process      string `json:"process"`
	Serves       string `json:"serves"`
	Pod          string `json:"pod"`
	RegisteredAt string `json:"registered_at"`
	EndedAt      string `json:"ended_at"`
	Proved       bool   `json:"proved"`
}

type policyInventoryAddress struct {
	Serves    string                   `json:"serves"`
	Processes []policyInventoryProcess `json:"processes"`
}

type policyInventoryProcess struct {
	Process                     string `json:"process"`
	Pod                         string `json:"pod"`
	Serves                      string `json:"serves"`
	ActiveGeneration            string `json:"active_generation"`
	ActiveProfileFileDigest     string `json:"active_profile_file_digest"`
	ActiveConfigurationDigest   string `json:"active_configuration_digest"`
	ActiveSnapshotDigest        string `json:"active_snapshot_digest"`
	PreparedGeneration          string `json:"prepared_generation"`
	PreparedProfileFileDigest   string `json:"prepared_profile_file_digest"`
	PreparedConfigurationDigest string `json:"prepared_configuration_digest"`
	PreparedSnapshotDigest      string `json:"prepared_snapshot_digest"`
	PreparedAt                  string `json:"prepared_at"`
	Serving                     bool   `json:"serving"`
	Draining                    bool   `json:"draining"`
	RegisteredAt                string `json:"registered_at"`
	SeenAt                      string `json:"seen_at"`
	Live                        bool   `json:"live"`
}

func runPolicyAddresses(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("broker "+policyAddressesCommand, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, policyAddressesUsage) }
	asJSON := flags.Bool(policyAddressesJSONFlag, false, "print one canonical JSON document in place of the lines")
	preparedFor := flags.String(policyAddressesPreparedForFlag, "", "the activation request file: answer whether every address it names is prepared")
	servedBy := flags.String(policyAddressesServedFlag, "", "the activation request file: answer whether every process serves the policy it names")
	retire := flags.String(policyAddressesRetireFlag, "", "the address to take off the list, as "+policyAddressesCommand+" prints it")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
	preparing, confirming, retiring := given[policyAddressesPreparedForFlag], given[policyAddressesServedFlag], given[policyAddressesRetireFlag]
	asked, path, address := policyAddressesPreparedForFlag, strings.TrimSpace(*preparedFor), strings.TrimSpace(*retire)
	if confirming {
		asked, path = policyAddressesServedFlag, strings.TrimSpace(*servedBy)
	}
	asking := preparing || confirming
	if flags.NArg() != 0 || preparing && confirming || asking && path == "" || retiring && (address == "" || asking || *asJSON) {
		flags.Usage()
		return 2
	}
	var request policyrev.ActivationRequest
	if asking {
		var err error
		if request, err = readActivationRequest(path); err != nil {
			fmt.Fprintf(stderr, "%s: --%s %v\n", policyAddressesCommand, asked, err)
			return 2
		}
	}
	cfg, err := config.LoadDatabase(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", policyAddressesCommand, err)
		return 2
	}
	database := "BROKER_DATABASE_URL " + redact.URL(cfg.DatabaseURL)
	st, err := openStore(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s: %v\n", policyAddressesCommand, database, err)
		return exitUnknown
	}
	defer st.Close()
	if retiring {
		retired, registered, err := st.RetirePolicyAddress(ctx, address)
		switch {
		case err != nil:
			fmt.Fprintf(stderr, "%s: %s: retire %s: %v\n", policyAddressesCommand, database, address, err)
			return exitUnknown
		case !retired && registered > 0:
			fmt.Fprintf(stderr, "%s: %s has %d registered processes, any silent one among them; each leaves at its clean stop, or once the next process of its pod proves that it has exited\n",
				policyAddressesCommand, address, registered)
			return 1
		case !retired:
			fmt.Fprintf(stderr, "%s: %s holds no address %s\n", policyAddressesCommand, database, address)
			return 1
		}
		fmt.Fprintf(stdout, "retired %s\n", address)
		return 0
	}
	readAt := time.Now()
	recorded, err := st.PolicyInventory(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s: read the addresses: %v\n", policyAddressesCommand, database, err)
		return exitUnknown
	}
	inventory := newPolicyInventory(readAt, recorded)
	switch {
	case preparing:
		ready, _, waiting, err := st.PolicyPreparedFor(ctx, request)
		if err != nil {
			fmt.Fprintf(stderr, "%s: %s: read whether request %s is prepared: %v\n", policyAddressesCommand, database, request.ID, err)
			return exitUnknown
		}
		inventory.answer(request.ID, ready, waiting)
	case confirming:
		if err := inventory.confirm(request); err != nil {
			fmt.Fprintf(stderr, "%s: --%s %v\n", policyAddressesCommand, asked, err)
			return 2
		}
	}
	if *asJSON {
		line, err := policy.CanonicalJSON(inventory)
		if err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", policyAddressesCommand, err)
			return exitUnknown
		}
		fmt.Fprintf(stdout, "%s\n", line)
	} else {
		inventory.writeLines(stdout)
	}
	return inventory.exit(database, stderr)
}

func newPolicyInventory(readAt time.Time, recorded store.PolicyInventory) *policyInventory {
	inventory := &policyInventory{IdentityVersion: policyInventoryVersion, ReadAt: policyTime(readAt),
		Covered:   policyInventoryCover{From: policyTime(recorded.CompleteFrom), To: policyTime(recorded.CompleteTo)},
		Addresses: make([]policyInventoryAddress, 0, len(recorded.Addresses)), Ended: make([]policyInventoryEnd, 0, len(recorded.Ended))}
	for _, e := range recorded.Ended {
		inventory.Ended = append(inventory.Ended, policyInventoryEnd{Process: e.Process, Serves: e.Serves, Pod: e.Pod,
			RegisteredAt: policyTime(e.RegisteredAt), EndedAt: policyTime(e.EndedAt), Proved: e.Proved})
	}
	for _, a := range recorded.Addresses {
		processes := make([]policyInventoryProcess, 0, len(a.Processes))
		for _, p := range a.Processes {
			processes = append(processes, policyInventoryProcess{
				Process:                     p.Process,
				Pod:                         p.Pod,
				Serves:                      p.Serves,
				ActiveGeneration:            strconv.FormatInt(p.ProfileGeneration, 10),
				ActiveProfileFileDigest:     p.ProfileFileDigest,
				ActiveConfigurationDigest:   p.ConfigurationDigest,
				ActiveSnapshotDigest:        p.SnapshotDigest,
				PreparedGeneration:          strconv.FormatInt(p.PreparedGeneration, 10),
				PreparedProfileFileDigest:   p.PreparedProfileFileDigest,
				PreparedConfigurationDigest: p.PreparedConfigurationDigest,
				PreparedSnapshotDigest:      p.PreparedSnapshotDigest,
				PreparedAt:                  policyTime(p.PreparedAt),
				Serving:                     p.Serving,
				Draining:                    p.Draining,
				RegisteredAt:                policyTime(p.RegisteredAt),
				SeenAt:                      policyTime(p.SeenAt),
				Live:                        p.Live,
			})
		}
		inventory.Addresses = append(inventory.Addresses, policyInventoryAddress{Serves: a.Serves, Processes: processes})
	}
	return inventory
}

func policyTime(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339Nano)
}

// answer records whether request is prepared. The addresses and ready come from two reads, so a
// process that registers between them must not make an inventory that lists none a prepared one.
func (i *policyInventory) answer(request string, ready bool, waiting []string) {
	prepared := ready && i.unread() == ""
	i.RequestID, i.Prepared, i.Waiting = &request, &prepared, append([]string{}, waiting...)
}

// confirm records whether every process i holds, a draining and a silent one included, serves the
// policy request names, and whether each address it names has a process. A process that waits for its
// generation to activate names it with no snapshot, and serves nobody yet.
func (i *policyInventory) confirm(request policyrev.ActivationRequest) error {
	number, err := request.Generation()
	if err != nil {
		return err
	}
	generation, waiting, held := strconv.FormatInt(number, 10), []string{}, map[string]bool{}
	for _, a := range i.Addresses {
		held[a.Serves] = len(a.Processes) > 0
		for _, p := range a.Processes {
			if p.ActiveGeneration != generation || p.ActiveProfileFileDigest != request.ProfileFileDigest ||
				p.ActiveConfigurationDigest != request.ConfigurationDigest || p.ActiveSnapshotDigest == "" {
				waiting = append(waiting, fmt.Sprintf("%s: process %s serves generation %s, profile file %s, configuration %s, snapshot %q",
					a.Serves, p.Process, p.ActiveGeneration, p.ActiveProfileFileDigest, p.ActiveConfigurationDigest, p.ActiveSnapshotDigest))
			}
		}
	}
	for _, serves := range request.Addresses {
		if !held[serves] {
			waiting = append(waiting, serves+": no process is registered there")
		}
	}
	served := len(waiting) == 0 && i.unread() == ""
	i.RequestID, i.Served, i.Waiting = &request.ID, &served, waiting
	return nil
}

// verdict is what i answers of its request, as a word and whether it holds.
func (i *policyInventory) verdict() (word string, holds bool) {
	if i.Served != nil {
		return "served", *i.Served
	}
	return "prepared", *i.Prepared
}

// unread is the read that found nothing, of the addresses or of the processes at them, and "" where
// i holds a process.
func (i *policyInventory) unread() string {
	serves := make([]string, 0, len(i.Addresses))
	for _, a := range i.Addresses {
		if len(a.Processes) > 0 {
			return ""
		}
		serves = append(serves, a.Serves)
	}
	if len(serves) == 0 {
		return "no address is recorded at all: policy_addresses is empty"
	}
	return "addresses are recorded with no process at any of them: policy_replicas holds no row at " + strings.Join(serves, ", ")
}

// writeLines names each live process with the policy it serves, and each process whose row is not
// live with its last beat: an activation waits for the second as it does for the first.
func (i *policyInventory) writeLines(w io.Writer) {
	for _, a := range i.Addresses {
		live := 0
		for _, p := range a.Processes {
			if p.Live {
				live++
			}
		}
		fmt.Fprintf(w, "%s live=%d\n", a.Serves, live)
		for _, p := range a.Processes {
			if !p.Live {
				fmt.Fprintf(w, "  %s silent since %s\n", p.Process, p.SeenAt)
				continue
			}
			fmt.Fprintf(w, "  %s generation=%s profile_file=%s configuration=%s snapshot=%s serving=%t\n",
				p.Process, p.ActiveGeneration, p.ActiveProfileFileDigest, p.ActiveConfigurationDigest, p.ActiveSnapshotDigest, p.Serving)
		}
	}
	if i.RequestID != nil {
		word, holds := i.verdict()
		fmt.Fprintf(w, "request %s %s=%t\n", *i.RequestID, word, holds)
	}
}

func (i *policyInventory) exit(database string, stderr io.Writer) int {
	unread := i.unread()
	if i.RequestID == nil {
		if unread == "" {
			return 0
		}
		fmt.Fprintf(stderr, "%s: %s: UNKNOWN: %s\n", policyAddressesCommand, database, unread)
		return exitUnknown
	}
	word, holds := i.verdict()
	switch {
	case unread != "":
		fmt.Fprintf(stderr, "%s: %s: UNKNOWN: whether request %s is %s: %s\n", policyAddressesCommand, database, *i.RequestID, word, unread)
		return exitUnknown
	case holds:
		return 0
	}
	fmt.Fprintf(stderr, "%s: %s: request %s is not %s at every address it names\n", policyAddressesCommand, database, *i.RequestID, word)
	for _, line := range i.Waiting {
		fmt.Fprintf(stderr, "%s: %s\n", policyAddressesCommand, line)
	}
	return 1
}

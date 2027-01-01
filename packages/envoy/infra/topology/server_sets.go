package topology

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	reconcile "github.com/cybermonklabs/legion/packages/envoy/internal/topology"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const (
	todaySet  = "today"
	nativeSet = "native"
	oneSet    = "one"

	setRefusal = "--set is today, native or one"
)

func isSet(set string) bool { return slices.Contains([]string{todaySet, nativeSet, oneSet}, set) }

func isOn(set, stream string) (bool, error) {
	if set == oneSet {
		return true, nil
	}
	servers, err := topology.ServersOf(stream)
	return (servers == topology.NativeServers) == (set == nativeSet), err
}

func readersOn(set string) ([]topology.FixedReader, error) {
	var own []topology.FixedReader
	for _, reader := range topology.FanoutLogReaders() {
		on, err := isOn(set, reader.Stream)
		if err != nil {
			return nil, err
		}
		if on {
			own = append(own, reader)
		}
	}
	return own, nil
}

func divideRows(set string, rows []topology.Store) (own, others []topology.Store, err error) {
	own = make([]topology.Store, 0, len(rows))
	for _, row := range rows {
		on, err := isOn(set, row.Name())
		if err != nil {
			return nil, nil, err
		}
		if on {
			own = append(own, row)
		} else {
			others = append(others, row)
		}
	}
	return own, others, nil
}

func otherServers(set string) string {
	if set == nativeSet {
		return "today's servers"
	}
	return "the native servers"
}

func wrongSet(set, stream string) string {
	return fmt.Sprintf("%s belongs on %s, and the run is for --set %s", stream, otherServers(set), set)
}

func refuseCluster(set, cluster string) error {
	native := slices.Contains(strings.Split(cluster, "-"), nativeSet)
	if native == (set == nativeSet) {
		return nil
	}
	if native {
		return fmt.Errorf("the cluster %q is native by its name, and --set %s is for other servers; nothing was read or changed", cluster, set)
	}
	return fmt.Errorf("the cluster %q is not native by its name, and --set native is for native servers; nothing was read or changed", cluster)
}

func nameStrays(ctx context.Context, conn reconcile.Requester, set string, others []topology.Store, program string, stdout, stderr io.Writer) {
	for _, row := range others {
		stands, err := reconcile.Stands(ctx, conn, row)
		if err != nil {
			stderrf(stderr, "%s: could not look for stores that belong on %s: %v\n", program, otherServers(set), requestError(ctx, err))
			return
		}
		if !stands {
			continue
		}
		if _, err := fmt.Fprintf(stdout, "stream %s stands here and belongs on %s: left as it is\n", row.Name(), otherServers(set)); err != nil {
			printOutputError(stderr, program, "a store that belongs on "+otherServers(set), err)
			return
		}
	}
}

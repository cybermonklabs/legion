package daemon

import (
	"bufio"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

func TestDaemonPoolMetricsReadItsLivePool(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	d := startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))
	response, err := d.client.Get(d.base + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("metrics returned %d", response.StatusCode)
	}
	counts := map[string]float64{}
	scan := bufio.NewScanner(response.Body)
	for scan.Scan() {
		for _, state := range []string{"acquired", "idle", "constructing"} {
			prefix := fmt.Sprintf(`legion_db_pool_connections{project="%s",state="%s"} `, cfg.Project, state)
			if value, ok := strings.CutPrefix(scan.Text(), prefix); ok {
				n, err := strconv.ParseFloat(value, 64)
				if err != nil {
					t.Fatal(err)
				}
				counts[state] = n
			}
		}
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	if len(counts) != 3 || counts["acquired"]+counts["idle"]+counts["constructing"] < 1 {
		t.Fatalf("pool metrics = %v, want all three states and at least one connection", counts)
	}
}

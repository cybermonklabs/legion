//go:build unix

package main

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

func TestZZSides(t *testing.T) {
	names := []string{"main", "ours"}
	binaries := []string{os.Getenv("SIDE_MAIN"), os.Getenv("SIDE_OURS")}
	rounds, _ := strconv.Atoi(os.Getenv("SIDE_ROUNDS"))
	trades, _ := strconv.Atoi(os.Getenv("SIDE_TRADES"))
	hub := startLoginHub(t)
	missing := filepath.Join(t.TempDir(), "missing.json")
	for round := range rounds {
		for _, side := range []int{round % 2, 1 - round%2} {
			var alone time.Duration
			for range 5 {
				began := time.Now()
				_ = exec.Command(binaries[side], "policy-head", "--against", missing).Run()
				alone += time.Since(began)
			}
			fmt.Printf("ROW process %s %d %.3f\n", names[side], round, float64(alone.Microseconds())/5000)
			t.Run(fmt.Sprintf("%s-%d", names[side], round), func(t *testing.T) {
				cluster, github := oidctest.New(t), oidctest.New(t)
				clusterKey := cluster.PublishKey(t, "cluster-key")
				github.PublishKey(t, "github-key")
				env := append(exchangeEnv(t, storetest.URL(t), cluster, github, longAccessSeconds), calloutSeedEnv(t, hub.keys)...)
				env = append(env, "BROKER_NATS_URLS="+hub.server.URL(), giveUpLine(t))
				began := time.Now()
				broker := startBroker(t, brokerOptions{Binary: binaries[side], Env: slices.Clone(env)})
				listening := time.Since(began)
				for {
					if status, _ := healthz(t, broker.Addr); status == http.StatusOK {
						break
					}
					time.Sleep(time.Millisecond)
				}
				healthy := time.Since(began)
				fmt.Printf("ROW listening %s %d %.3f\n", names[side], round, float64(listening.Microseconds())/1000)
				fmt.Printf("ROW healthy %s %d %.3f\n", names[side], round, float64(healthy.Microseconds())/1000)
				live := newLiveBroker(broker.Addr, proofKey(t))
				live.registered(t, mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, firstPodUID), heldSession, accountToken(t, cluster, clusterKey, registrarAccount))
				var took []time.Duration
				for range trades {
					form := exchangeForm(mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, firstPodUID), heldSession)
					sent := time.Now()
					live.exchanged(t, form)
					took = append(took, time.Since(sent))
				}
				slices.Sort(took)
				fmt.Printf("ROW exchange %s %d %.3f\n", names[side], round, float64(took[len(took)/2].Microseconds())/1000)
			})
		}
	}
}

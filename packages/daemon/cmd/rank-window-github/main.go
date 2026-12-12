// rank-window-github serves the browser stack pass's GitHub fixture, and that pass alone runs it.
// Its input contains external repository, pull-request and review facts, never ranks or passes.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/rankwindowgithub"
)

type repository struct {
	Repository string
	Base       string
	Pulls      []rankwindowgithub.Pull
}

func main() {
	fixture := flag.String("fixture", "", "JSON file containing external repository and pull-request facts (required)")
	flag.Parse()
	if *fixture == "" || flag.NArg() != 0 {
		log.Fatal("supply --fixture <file> and no positional arguments")
	}
	data, err := os.Open(*fixture)
	if err != nil {
		log.Fatal(err)
	}
	var repositories []repository
	decoder := json.NewDecoder(data)
	decoder.DisallowUnknownFields()
	err = decoder.Decode(&repositories)
	_ = data.Close()
	if err != nil {
		log.Fatal(err)
	}
	if len(repositories) == 0 {
		log.Fatal("the fixture contains no repositories")
	}
	var root *rankwindowgithub.GitHub
	for _, repo := range repositories {
		github := rankwindowgithub.New(repo.Repository, repo.Base, log.Fatalf)
		for _, pull := range repo.Pulls {
			github.Put(pull)
		}
		if root == nil {
			root = github
		} else {
			root.Add(github)
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	server := &http.Server{Handler: root, ReadHeaderTimeout: 5 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	fmt.Printf("rank-window-github listening http://%s\n", listener.Addr())
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	<-drained
}

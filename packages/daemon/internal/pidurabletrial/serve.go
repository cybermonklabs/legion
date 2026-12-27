package pidurabletrial

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
)

type serving struct {
	Address  string
	PortFile string
	Key      string
}

var pathSegment = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func (s serving) prepare() error {
	if s.Key != "" && !pathSegment.MatchString(s.Key) {
		return errors.New("--key is no path segment of letters, digits, - and _")
	}
	if s.PortFile == "" {
		return nil
	}
	if err := os.Remove(s.PortFile); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove the port file of an earlier run: %w", err)
	}
	return nil
}

func (s serving) writePort(address net.Addr) error {
	if s.PortFile == "" {
		return nil
	}
	_, port, err := net.SplitHostPort(address.String())
	if err != nil {
		return err
	}
	partial := s.PortFile + "." + strconv.Itoa(os.Getpid())
	if err := os.WriteFile(partial, []byte(port), 0o600); err != nil {
		return err
	}
	return os.Rename(partial, s.PortFile)
}

func (s serving) below(handler http.Handler) http.Handler {
	if s.Key == "" {
		return handler
	}
	prefix := "/" + s.Key
	stripped := http.StripPrefix(prefix, handler)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, prefix+"/") {
			http.NotFound(w, r)
			return
		}
		stripped.ServeHTTP(w, r)
	})
}

func serve(ctx context.Context, at serving, handler http.Handler, log *slog.Logger) error {
	listener, err := net.Listen("tcp", at.Address)
	if err != nil {
		return err
	}
	if err := at.writePort(listener.Addr()); err != nil {
		return errors.Join(fmt.Errorf("write the port file: %w", err), listener.Close())
	}
	server := &http.Server{Handler: at.below(handler)}
	stopped := make(chan error, 1)
	cancel := context.AfterFunc(ctx, func() { stopped <- server.Shutdown(context.WithoutCancel(ctx)) })
	log.Info("trial: listening", "address", listener.Addr().String())
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		cancel()
		return err
	}
	return <-stopped
}

func healthy(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }

func readJSON(w http.ResponseWriter, r *http.Request, into any) bool {
	if err := json.NewDecoder(r.Body).Decode(into); err != nil {
		http.Error(w, "the request's body does not decode: "+err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

func respond(w http.ResponseWriter, log *slog.Logger, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := writeJSON(w, value); err != nil {
		log.Warn("trial: the caller did not read its answer", "error", err)
	}
}

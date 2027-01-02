package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"go.opentelemetry.io/otel"
	"google.golang.org/grpc/grpclog"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/logmask"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/logging"
)

func setUpLogging(stderr io.Writer) {
	logmask.SetDefault(logging.NewCloudHandlerThrough(stderr, logmask.Writer))
	grpclog.SetLoggerV2(grpcLog{})
	otel.SetLogger(logr.FromSlogHandler(slog.Default().Handler()))
}

const logPersonIDCommand = "log-person-id"

func runLogPersonID(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	usage := func() int {
		fmt.Fprintln(stderr, "broker: usage: supply one email address on standard input to broker log-person-id")
		return 2
	}
	if len(args) != 0 {
		return usage()
	}
	input := bufio.NewScanner(stdin)
	if !input.Scan() {
		return usage()
	}
	address := strings.TrimSpace(input.Text())
	if address == "" || !strings.Contains(address, "@") {
		return usage()
	}
	failed := func(err error) int {
		fmt.Fprintf(stderr, "%s: %v\n", logPersonIDCommand, err)
		return 1
	}
	cfg, err := config.LoadDatabase(os.Getenv)
	if err != nil {
		return failed(err)
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		return failed(err)
	}
	defer st.Close()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	pinned, err := oauthstore.New(st.Pool).PinIssuer(ctx)
	if err != nil {
		return failed(err)
	}
	secret, err := oauthstore.IssuerSecret(pinned)
	if err != nil {
		return failed(err)
	}
	ids, err := answer.NewLogPersonIDs(secret)
	if err != nil {
		return failed(err)
	}
	if _, err := fmt.Fprintln(stdout, ids.For(address)); err != nil {
		return failed(err)
	}
	return 0
}

const grpcMessage = "broker: grpc"

type grpcLog struct{}

func (grpcLog) line(level slog.Level, text string) {
	slog.Log(context.Background(), level, grpcMessage, answer.ClipFields([]any{"text", strings.TrimSuffix(text, "\n")})...)
}

func (l grpcLog) Info(args ...any)   { l.line(slog.LevelDebug, fmt.Sprint(args...)) }
func (l grpcLog) Infoln(args ...any) { l.line(slog.LevelDebug, fmt.Sprintln(args...)) }
func (l grpcLog) Infof(format string, args ...any) {
	l.line(slog.LevelDebug, fmt.Sprintf(format, args...))
}
func (l grpcLog) Warning(args ...any)   { l.line(slog.LevelDebug, fmt.Sprint(args...)) }
func (l grpcLog) Warningln(args ...any) { l.line(slog.LevelDebug, fmt.Sprintln(args...)) }
func (l grpcLog) Warningf(format string, args ...any) {
	l.line(slog.LevelDebug, fmt.Sprintf(format, args...))
}
func (l grpcLog) Error(args ...any)   { l.line(slog.LevelError, fmt.Sprint(args...)) }
func (l grpcLog) Errorln(args ...any) { l.line(slog.LevelError, fmt.Sprintln(args...)) }
func (l grpcLog) Errorf(format string, args ...any) {
	l.line(slog.LevelError, fmt.Sprintf(format, args...))
}
func (grpcLog) V(level int) bool { return level <= 0 }

func (l grpcLog) Fatal(args ...any) {
	l.line(slog.LevelError, fmt.Sprint(args...))
	os.Exit(1)
}

func (l grpcLog) Fatalln(args ...any) {
	l.line(slog.LevelError, fmt.Sprintln(args...))
	os.Exit(1)
}

func (l grpcLog) Fatalf(format string, args ...any) {
	l.line(slog.LevelError, fmt.Sprintf(format, args...))
	os.Exit(1)
}

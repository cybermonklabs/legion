package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/go-logr/logr"
	"go.opentelemetry.io/otel"
	"google.golang.org/grpc/grpclog"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/answer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/logmask"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
)

func setUpLogging(stderr io.Writer) {
	logmask.SetDefault(logging.NewCloudHandlerThrough(stderr, logmask.Writer))
	grpclog.SetLoggerV2(grpcLog{})
	otel.SetLogger(logr.FromSlogHandler(slog.Default().Handler()))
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

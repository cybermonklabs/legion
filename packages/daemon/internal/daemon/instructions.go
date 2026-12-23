package daemon

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/config"
)

type instructionsCopies struct {
	log   *slog.Logger
	mu    sync.Mutex
	files []instructionsCopy
}

type instructionsCopy struct {
	source   string
	read     func() ([]byte, error)
	write    func([]byte) error
	contents []byte
	failure  string
}

func readArmInstructions(experiment string, variant config.Variant) ([]byte, error) {
	if variant.MemoryBlock {
		return config.ReadMemoryInstructions(variant.InstructionsPath)
	}
	return config.ReadVariantInstructions(experiment, variant.Name, variant.InstructionsPath)
}

func writeInstructionsCopies(cfg config.Config, reads bootReads, log *slog.Logger) (copies *instructionsCopies, deployment, guidance string, err error) {
	copies = &instructionsCopies{log: log}
	keep := func(file instructionsCopy) error {
		if err := file.write(file.contents); err != nil {
			return err
		}
		copies.files = append(copies.files, file)
		return nil
	}
	if reads.instructions != nil {
		if err := keep(instructionsCopy{
			source:   cfg.InstructionsPath,
			contents: reads.instructions,
			read:     cfg.ReadInstructions,
			write: func(contents []byte) error {
				return config.WriteDeploymentInstructions(contents, cfg.StateDir, cfg.Project)
			},
		}); err != nil {
			return nil, "", "", err
		}
		deployment = config.DeploymentInstructionsCopy(cfg.StateDir)
	}
	if reads.planGuidance != nil {
		if err := keep(instructionsCopy{
			source:   cfg.PlanGuidancePath,
			contents: reads.planGuidance,
			read:     cfg.ReadPlanGuidance,
			write: func(contents []byte) error {
				return config.WritePlanGuidance(contents, cfg.StateDir, cfg.Project)
			},
		}); err != nil {
			return nil, "", "", err
		}
		guidance = config.PlanGuidanceCopy(cfg.StateDir)
	}
	for _, arm := range reads.variantInstructions {
		experiment, variant := arm.experiment, arm.variant
		if err := keep(instructionsCopy{
			source:   variant.InstructionsPath,
			contents: arm.contents,
			read:     func() ([]byte, error) { return readArmInstructions(experiment, variant) },
			write: func(contents []byte) error {
				return config.WriteVariantInstructions(contents, cfg.StateDir, cfg.Project, experiment, variant)
			},
		}); err != nil {
			return nil, "", "", err
		}
	}
	for _, prompt := range reads.rolePrompts {
		name, stateDir := prompt.name, cfg.StateDir
		if err := keep(instructionsCopy{
			source:   prompt.source,
			contents: prompt.words,
			read:     prompt.read,
			write: func(contents []byte) error {
				return config.WriteRolePrompt(contents, stateDir, name)
			},
		}); err != nil {
			return nil, "", "", err
		}
	}
	return copies, deployment, guidance, nil
}

func (c *instructionsCopies) refresh(ctx context.Context) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.files {
		file := &c.files[i]
		contents, err := file.read()
		switch {
		case err != nil:
			file.refused(ctx, c.log, slog.LevelWarn, "the file no longer reads", err)
		case bytes.Equal(contents, file.contents):
			if file.failure != "" {
				file.failure = ""
				c.log.InfoContext(ctx, "legion daemon reads an instructions file again, and it holds the text each launch carried meanwhile",
					"file", file.source, "bytes", len(contents))
			}
		default:
			if err := file.write(contents); err != nil {
				file.refused(ctx, c.log, slog.LevelError, "its copy could not be replaced", err)
				continue
			}
			file.contents, file.failure = contents, ""
			c.log.InfoContext(ctx, "legion daemon read an edited instructions file: each launch from now carries it, and each running role keeps the text it launched with",
				"file", file.source, "bytes", len(contents))
		}
	}
}

func (f *instructionsCopy) refused(ctx context.Context, log *slog.Logger, level slog.Level, why string, err error) {
	cause := err
	for inner := errors.Unwrap(cause); inner != nil; inner = errors.Unwrap(cause) {
		cause = inner
	}
	if refusal := why + ": " + cause.Error(); refusal != f.failure {
		f.failure = refusal
		log.Log(ctx, level, "legion daemon launches with the instructions it last read: "+why, "file", f.source, "error", err)
	}
}

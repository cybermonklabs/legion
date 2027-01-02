package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
	"github.com/cybermonklabs/legion/packages/envoy/topicmatch"
)

func keeper(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("keeper", flag.ContinueOnError)
	file := flags.String("consumer", "", "the keeper consumer's info, as nats consumer info --json writes it")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *file == "" {
		return errors.New("keeper: -consumer is required")
	}
	data, err := os.ReadFile(*file)
	if err != nil {
		return fmt.Errorf("%w: %w", errKeeperUnknown, err)
	}
	filters, err := keeperFilters(data)
	if err != nil {
		return fmt.Errorf("%w: %w", errKeeperUnknown, err)
	}
	if len(filters) == 0 {
		return fmt.Errorf("%w: the keeper has no filter, so it keeps every subject", errKeeperUnknown)
	}
	if missing := keeperMissingSubjects(filters, testnatsstream.Subjects()); len(missing) != 0 {
		return fmt.Errorf("keeper: notification subjects not retained: %q", missing)
	}
	fmt.Fprintf(out, "keeper: %d filters retain every notification subject\n", len(filters))
	return nil
}

var errKeeperUnknown = errors.New("keeper: cannot judge the keeper")

func exitCode(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errKeeperUnknown):
		return 2
	}
	return 1
}

func keeperFilters(info []byte) ([]string, error) {
	var consumer struct {
		Config struct {
			FilterSubject  string   `json:"filter_subject"`
			FilterSubjects []string `json:"filter_subjects"`
		} `json:"config"`
	}
	if err := json.Unmarshal(info, &consumer); err != nil {
		return nil, fmt.Errorf("read the consumer's info: %w", err)
	}
	var filters []string
	for _, filter := range append(consumer.Config.FilterSubjects, consumer.Config.FilterSubject) {
		if filter != "" {
			filters = append(filters, filter)
		}
	}
	return filters, nil
}

func keeperMissingSubjects(filters, subjects []string) []string {
	var missing []string
	for _, subject := range subjects {
		covered := false
		for _, filter := range filters {
			if topicmatch.SubjectContains(filter, subject) {
				covered = true
				break
			}
		}
		if !covered {
			missing = append(missing, subject)
		}
	}
	return missing
}

package testport

import (
	"errors"
	"fmt"
)

func RetryAddressInUse(start func() error) error {
	var failures []error
	for attempt := 1; attempt <= 3; attempt++ {
		err := start()
		if err == nil {
			return nil
		}
		failures = append(failures, fmt.Errorf("attempt %d: %w", attempt, err))
		if !AddressInUse(err) {
			break
		}
	}
	return errors.Join(failures...)
}

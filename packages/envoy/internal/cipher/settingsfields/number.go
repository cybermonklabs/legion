package settingsfields

import (
	"fmt"
	"strconv"
)

// WholeNumber reads the setting name, a whole number from lowest to highest, or otherwise where it is not set.
func WholeNumber(getenv func(string) string, name string, otherwise, lowest, highest int) (int, error) {
	raw := getenv(name)
	if raw == "" {
		return otherwise, nil
	}
	number, err := strconv.Atoi(raw)
	if err != nil || number < lowest || number > highest {
		return 0, fmt.Errorf("%s must be a whole number between %d and %d, got %q", name, lowest, highest, raw)
	}
	return number, nil
}

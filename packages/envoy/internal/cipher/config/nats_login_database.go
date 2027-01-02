package config

import "fmt"

// LoadNATSLoginDatabase reads the database of the login's own tables and no other setting. It refuses an environment
// that names none.
func LoadNATSLoginDatabase(getenv func(string) string) (NATSCallout, error) {
	var settings NATSCallout
	if err := loadNATSLoginDatabase(getenv, &settings); err != nil {
		return NATSCallout{}, err
	}
	if settings.LoginDatabaseURL == "" {
		return NATSCallout{}, fmt.Errorf("%s is not set, and it has to name the database of the NATS login", NATSLoginDatabaseVariable)
	}
	return settings, nil
}

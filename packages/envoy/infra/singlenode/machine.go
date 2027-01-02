package singlenode

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

func (u users) free(passwd string) error {
	content, err := os.ReadFile(passwd)
	if err != nil {
		return err
	}
	for line := range strings.Lines(string(content)) {
		fields := strings.Split(strings.TrimSpace(line), ":")
		if len(fields) < 3 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		number, err := strconv.Atoi(fields[2])
		if err != nil {
			continue
		}
		for service, id := range u {
			if number == id {
				return fmt.Errorf("the user %s of this machine has the number %d, which the service %s of this setup runs under, so that user could read what belongs to the service: give the user another number (usermod --uid)", fields[0], id, service)
			}
		}
	}
	return nil
}

func fixedRelease(tag string) error {
	if tag != "latest" {
		return nil
	}
	return errors.New("ENVOY_IMAGE_TAG=latest names another release after each new one, and then the listener no longer fits the rest of this setup: in .env, write the release that you checked out, such as ENVOY_IMAGE_TAG=105.0.0 for the tag legion-envoy-v105.0.0")
}

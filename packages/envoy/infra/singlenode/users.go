package singlenode

import (
	"fmt"
	"strconv"
	"strings"
)

type users map[string]int

func (u users) add(value string) error {
	service, number, _ := strings.Cut(value, ":")
	id, err := strconv.ParseUint(number, 10, 31)
	if service == "" || err != nil {
		return fmt.Errorf("%q is not <service>:<number>", value)
	}
	if id == 0 {
		return fmt.Errorf("%s has the number of root", service)
	}
	if _, twice := u[service]; twice {
		return fmt.Errorf("%s has two numbers", service)
	}
	u[service] = int(id)
	return nil
}

package main

import (
	"errors"
	"slices"
)

func ghWatchRefusal(command []string) error {
	if slices.Equal(command, []string{"pr", "checks"}) {
		return errors.New("`gh pr checks --watch` reads the checks from GitHub again and again until they finish, so it sends nothing. " +
			"Wait on Envoy instead: subscribe to notifications.github.<owner>.<repo>.pr.<n>.checks, which fires once the head's checks have all finished " +
			"(write each dot in the owner and the repository as _), then read the checks once with `gh pr checks <n>`")
	}
	return errors.New("`gh run watch` reads the run and its jobs from GitHub again and again until the run ends, so it sends nothing. " +
		"Wait on Envoy instead: subscribe to notifications.github.<owner>.<repo>.job.<run_id>.completed for a job of a default-branch run with no pull request, " +
		"notifications.github.<owner>.<repo>.workflow.<file>.completed for another run with no pull request, " +
		"or notifications.github.<owner>.<repo>.pr.<n>.checks for a pull request's checks " +
		"(write each dot in the owner, the repository and the file name as _), then read the run once with `gh run view <run_id>`")
}

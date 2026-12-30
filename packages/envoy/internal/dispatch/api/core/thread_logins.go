package core

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func MovedLogins(logins []string, moved ...string) []string {
	if logins == nil {
		logins = []string{}
	}
	for _, person := range moved {
		login := model.CanonicalLogin(person)
		if login == "" || slices.Contains(logins, login) {
			continue
		}
		logins = append(logins, login)
	}
	slices.Sort(logins)
	return logins
}

func CommentThread(comment model.Comment) string {
	switch {
	case comment.AskID != nil:
		return *comment.AskID
	case comment.ReplyTo != nil:
		return *comment.ReplyTo
	}
	return comment.ID
}

func DirectThreadLogins(root model.Actor) []string {
	if root.Kind != "user" {
		return []string{}
	}
	return MovedLogins(nil, root.ID)
}

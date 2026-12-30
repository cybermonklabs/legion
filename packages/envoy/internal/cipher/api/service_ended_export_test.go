package api

import (
	"maps"
)

const (
	CallerLauncher = "launcher"
	CallerSession  = "session"
	CallerPerson   = "person in a browser"
	CallerPublic   = "public"
)

type CallerRoute struct{ Method, Pattern, Class string }

func CallerRoutes() []CallerRoute {
	classes := maps.Clone(keySetClasses)
	maps.Copy(classes, map[routeAuth]string{
		authLauncher: CallerLauncher, authProof: CallerSession, authRenewProof: CallerSession,
		authSignIn: CallerPerson, authNone: CallerPublic,
	})
	var rows []CallerRoute
	for _, route := range routes() {
		rows = append(rows, CallerRoute{Method: route.Method, Pattern: route.Pattern, Class: classes[route.Handler.auth]})
	}
	return rows
}

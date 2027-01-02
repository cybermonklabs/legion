package api

// TokenAnswerRoutes is the method and pattern of every registered account route that requires
// token introspection authority. Revocation tests use it to cover each independent answer holder.
// The route of the hub's login is not one: that login asks anew for each sign-in and keeps no answer.
func TokenAnswerRoutes() [][2]string {
	return tokenAnswerRoutes(routes())
}

func tokenAnswerRoutes(registered []apiRoute) [][2]string {
	var rows [][2]string
	for _, route := range registered {
		if route.Handler.auth == authAccount && route.Handler.power&readsTokensBack != 0 {
			rows = append(rows, [2]string{route.Method, route.Pattern})
		}
	}
	return rows
}

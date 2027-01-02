package secretstore

func PermissionsOf(calls map[string][]string) map[string]bool {
	all := map[string]bool{}
	for _, needs := range calls {
		for _, permission := range needs {
			all[permission] = true
		}
	}
	return all
}

const PermissionNotNamed = "a permission this client does not name (not printed)"

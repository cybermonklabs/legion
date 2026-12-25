package host

func ResolveListener(name string, args *ListenerArgs) error {
	_, err := resolveListener(name, args)
	return err
}

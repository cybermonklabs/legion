package aws

func (args *NatsServiceArgs) Validate() error {
	_, err := args.validate()
	return err
}

func (args *WebhookListenerArgs) Validate() error {
	_, err := args.validate()
	return err
}

func ResolveDispatch(name string, args *DispatchArgs) error {
	_, err := resolveDispatch(name, args)
	return err
}

var RdsHostRegion = rdsHostRegion

var RegionCABundle = regionCABundle

var RdsGlobalBundle = rdsGlobalBundle

var ClusterNameOf = clusterNameOf

var DispatchImageShape = dispatchImageShape

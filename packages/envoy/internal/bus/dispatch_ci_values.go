package bus

import "context"

func DispatchCIConfig() DispatchConsumerConfig {
	return dispatchConsumerConfig(DispatchCIDurableConfig())
}

func DispatchCIDifferences(deployed, wanted DispatchConsumerConfig) []string {
	return CIDurableDifferences(deployed.transport(), wanted.transport())
}

func (c *Client) CreateDispatchCIDurable(ctx context.Context, config DispatchConsumerConfig) error {
	return c.CreateCIDurable(ctx, config.transport())
}

func (c *Client) UpdateDispatchCIDurable(ctx context.Context, config DispatchConsumerConfig) (*DispatchConsumerInfo, error) {
	return dispatchConsumerInfo(c.UpdateCIDurable(ctx, config.transport()))
}

func DispatchCIStateConfig(state CIConsumerState) DispatchConsumerConfig {
	return dispatchConsumerConfig(state.Config)
}

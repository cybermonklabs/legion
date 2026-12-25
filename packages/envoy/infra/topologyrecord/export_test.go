package topologyrecord

import "context"

func InClusterAt(name Name, host, port, tokenFile, caFile string) ConfigMap {
	env := map[string]string{"KUBERNETES_SERVICE_HOST": host, "KUBERNETES_SERVICE_PORT": port}
	return &clusterConfigMap{name: name, getenv: func(key string) string { return env[key] }, tokenFile: tokenFile, caFile: caFile}
}

type ClusterRecord struct {
	client ConfigMap
	last   Object
}

func NewClusterRecord(namespace, name, host, port, tokenFile, caFile string) *ClusterRecord {
	return &ClusterRecord{client: InClusterAt(Name{Namespace: namespace, Name: name}, host, port, tokenFile, caFile)}
}

func (c *ClusterRecord) Read(ctx context.Context) (map[string]string, error) {
	object, err := c.client.Read(ctx)
	c.last = object
	return object.Data, err
}

func (c *ClusterRecord) Write(ctx context.Context, data map[string]string) error {
	object := c.last
	object.Data = data
	return c.client.Write(ctx, object)
}

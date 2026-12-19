package api

// 20261219121232 repository-cache-tls: The repository cache serves every route over TLS alone, with a certificate for its Service name that a CA of its own signs, and an issue pod's `workspace-init` reaches it only over TLS trusting that CA: `LEGION_REPOSITORY_CACHE_URL` is an `https://` URL, and the new `LEGION_REPOSITORY_CACHE_CA_FILE` names the CA certificate, which the pod's provisioning Secret now holds under `LEGION_REPOSITORY_CACHE_CA`; `workspace-init provision` refuses a cache URL that is not `https://` and one with no CA file. The cache also serves `lattice.objects.v1.Objects` over gRPC and `POST /v1/independent`, behind the same bearer token. The floor rises to this entry: a pod made before it whose clone is not complete re-runs its clone against the cache over plain HTTP with no CA, which the cache no longer answers, so every pod made before it is replaced.
const repositoryCacheTlsContract = 20261219121232

func init() {
	registerEntry(contractEntry{id: repositoryCacheTlsContract, slug: "repository-cache-tls"})
}

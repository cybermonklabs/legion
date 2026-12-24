def own_groups: ["admissionregistration.k8s.io", "apiextensions.k8s.io", "apiregistration.k8s.io",
  "authentication.k8s.io", "authorization.k8s.io", "certificates.k8s.io", "coordination.k8s.io",
  "discovery.k8s.io", "events.k8s.io", "flowcontrol.apiserver.k8s.io", "internal.apiserver.k8s.io",
  "metrics.k8s.io", "networking.k8s.io", "node.k8s.io", "rbac.authorization.k8s.io", "resource.k8s.io",
  "scheduling.k8s.io", "storage.k8s.io", "storagemigration.k8s.io"];
def discovered($names): [$names | split("\n")[] | select(length > 0) | {resource: (split(".")[0]), group: (split(".")[1:] | join("."))}];
def custom_resources($names):
  [discovered($names)[]
   | select(.group | contains("."))
   | select(.group as $g | own_groups | index($g) | not)];

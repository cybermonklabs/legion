# Response fixtures of the Cloud Storage double

These files hold the shapes of real Google answers.
`TestCloudStorageResponseFixtures` in `../fake_test.go` compares the status, the keys, the nesting and the JSON types of each answer of the double with its fixture.
It does not compare the values.

An issue pod of a Legion deployment captured the answers on 2026-11-25, between 22:17Z and 22:25Z.
The pod used its own read-only identity for build input and output, and `curl` with the token of the pod's metadata server.
Each file is the answer to one `curl` request, the request its section below names.
No command wrote to the bucket.
A script then replaced each identifying value with a placeholder.
No raw answer is kept, and no file names the deployment's bucket or project.

## The files

`metadata-email.txt` is the answer of the GCE metadata server to `instance/service-accounts/default/email` with the header `Metadata-Flavor: Google`.
It is plain text with no line feed.
The address is a placeholder.

`iam-sign-403.json` is the refusal of the IAM Credentials method `signBlob` for a service account that the pod may not sign as.
The status was 403.
The error id is a placeholder.

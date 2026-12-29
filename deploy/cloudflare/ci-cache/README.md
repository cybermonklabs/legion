# Legion CI's remote cache on Cloudflare R2

`Pulumi.yaml` manages the GitHub Actions secrets for the retained Bazel cache on Cloudflare R2:

- `LEGION_CACHE_R2_ENDPOINT`: the account's S3 host, `<account id>.r2.cloudflarestorage.com`, with no scheme, since bazel-remote's `--s3.endpoint` takes a host;
- `LEGION_CACHE_R2_BUCKET`: the bucket's name;
- `LEGION_CACHE_R2_ACCESS_KEY_ID` and `LEGION_CACHE_R2_SECRET_ACCESS_KEY`: the CI key.

The cache uses the S3 region `auto`.
R2 charges nothing for data sent out, so a job's downloads cost nothing; storage and requests are billed (https://developers.cloudflare.com/r2/pricing/).

## Credentials

The owner made the bucket and the CI key in the Cloudflare dashboard.
The CI key is an R2 API token with **Object Read & Write** on this bucket alone: it can read, write and list the bucket's objects, but it cannot read or change the bucket's settings, and it cannot reach any other bucket.
Its S3 form is an access key id, the token's id, and a secret access key, the SHA-256 of the token's value.
On the owner's laptop the token is the agent-tier key `R2_API_KEY_LEGION`, and its S3 form is `R2_ACCESS_KEY_ID` and `R2_SECRET_ACCESS_KEY`.

The current Legion CI workflows run without the Cloudflare R2 cache. Older workflow revisions that still configure the cache can use this key. Runs from forks receive no cache secret.

## Expiry rules

The bucket's expiry rules are set by hand in the dashboard (**R2 object storage**, the bucket, **Settings**, **Object Lifecycle Rules**), not by this stack, since the CI key cannot change them.
Each deletes objects by age, counted from upload, by prefix: `ac/` after 30 days, `cas/` and `cas.v2/` after 31, `scratch/` after 7.
Cloudflare's default rule ends an unfinished multipart upload after 7 days.
An object uploaded with the CI key under one of these prefixes shows its expiry date in its `x-amz-expiration` header, which is how a change to the rules can be checked without the dashboard.

## Running it

It runs from the owner's machine, with the AWS CLI profile `personal` for the stack's state and its KMS key, and a GitHub token that can write cybermonklabs/legion's Actions secrets:

```sh
cd deploy/cloudflare/ci-cache
# The state bucket is the AWS account's one bucket tagged purpose=pulumi-state.
state_bucket=$(for b in $(aws s3api list-buckets --profile personal --query 'Buckets[].Name' --output text); do
  aws s3api get-bucket-tagging --bucket "$b" --profile personal \
    --query "TagSet[?Key=='purpose'].Value" --output text 2>/dev/null | grep -qx pulumi-state && echo "$b"
done)
export PULUMI_BACKEND_URL="s3://$state_bucket?region=us-east-1&awssdk=v2&profile=personal"
pulumi stack select prod
pulumi preview --diff
GITHUB_TOKEN=$(gh auth token) pulumi up
```

Deploys come only from `main`.

## State and secrets

The stack's state is in the AWS account's S3 state bucket, under its own project name, and its config is encrypted with that account's KMS key `alias/pulumi-secrets`.
The Cloudflare account id, the R2 bucket's name and the CI key are encrypted leaves of the `unpublished` config object in `Pulumi.prod.yaml`; the ciphertext is safe to publish, since only that key decrypts it.
`pulumi config get --path unpublished.<leaf>` prints one.

The state bucket and the key are not in the stack, since the stack's state cannot live in a bucket the stack makes.
The state bucket has versioning on, so every earlier state can be read back.
They were made once with:

```sh
P="--profile personal --region us-east-1"
: "${STATE_BUCKET:?set STATE_BUCKET to the name of the new state bucket}"
aws s3api create-bucket --bucket "$STATE_BUCKET" $P
aws s3api put-bucket-tagging --bucket "$STATE_BUCKET" $P --tagging 'TagSet=[{Key=purpose,Value=pulumi-state}]'
aws s3api put-public-access-block --bucket "$STATE_BUCKET" $P \
  --public-access-block-configuration BlockPublicAcls=true,IgnorePublicAcls=true,BlockPublicPolicy=true,RestrictPublicBuckets=true
aws s3api put-bucket-ownership-controls --bucket "$STATE_BUCKET" $P \
  --ownership-controls 'Rules=[{ObjectOwnership=BucketOwnerEnforced}]'
aws s3api put-bucket-versioning --bucket "$STATE_BUCKET" $P --versioning-configuration Status=Enabled
aws s3api put-bucket-encryption --bucket "$STATE_BUCKET" $P \
  --server-side-encryption-configuration '{"Rules":[{"ApplyServerSideEncryptionByDefault":{"SSEAlgorithm":"AES256"},"BucketKeyEnabled":true}]}'
key=$(aws kms create-key $P --description 'Pulumi stack secrets' --query KeyMetadata.KeyId --output text)
aws kms enable-key-rotation --key-id "$key" $P
aws kms create-alias --alias-name alias/pulumi-secrets --target-key-id "$key" $P
```

To rotate the CI key, make a new token in the dashboard, store its two S3 values in the config, and apply:

```sh
secrets R2_ACCESS_KEY_ID R2_SECRET_ACCESS_KEY -- sh -c '
  printf %s "$R2_ACCESS_KEY_ID" | pulumi config set --path --secret unpublished.ciAccessKeyId
  printf %s "$R2_SECRET_ACCESS_KEY" | pulumi config set --path --secret unpublished.ciSecretAccessKey'
GITHUB_TOKEN=$(gh auth token) pulumi up
```

Then delete the old token in the dashboard.

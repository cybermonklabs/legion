# usage: gcs.sh list <prefix> | gcs.sh get <object>
set -o pipefail
auth() { curl -sSf -H 'Metadata-Flavor: Google' "http://${GCE_METADATA_HOST:-metadata.google.internal}/computeMetadata/v1/instance/service-accounts/default/token" | jq -r '"Authorization: Bearer " + .access_token'; }
B=https://storage.googleapis.com/storage/v1/b/theorem-build-io/o
case $1 in
  list) auth | curl -sSf -G -H @- --data-urlencode "prefix=$2" --data-urlencode 'delimiter=/' --data-urlencode 'maxResults=1000' "$B" | jq -r '.prefixes[]?, (.nextPageToken // empty | "MORE PAGES")' ;;
  get) auth | curl -sSf -H @- "$B/$(jq -rn --arg o "$2" '$o|@uri')?alt=media" ;;
esac

package aws

import "github.com/aws/aws-sdk-go-v2/aws"

var (
	LoadClients   = loadClients
	StoreFailure  = awsStoreFailure
	SignInFailure = awsSignInFailure
	Words         = awsWords
	FileName      = awsFileName

	CallPermissions = awsCallPermissions
	Permissions     = awsPermissions

	StoreOn         = storeOn
	WriterClientsOn = writerClientsOn
)

// WebIdentityToken is the reader the SDK reads AWS_WEB_IDENTITY_TOKEN_FILE through.
type WebIdentityToken = webIdentityToken

func SourceWords(sources []aws.CredentialSource) (phrase, another, prefix string) {
	s := awsSourceOf(sources)
	return s.phrase, s.another, s.prefix
}

package aws

import (
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/secretsmanager"
	"github.com/pulumi/pulumi-random/sdk/v4/go/random"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/eventstore"
)

// eventStorePasswordLength is the length of each password the store makes: 32 letters and digits,
// which the reader's DSN carries as they are.
const eventStorePasswordLength = 32

// eventStoreLogin is one ClickHouse login the store makes: its name, its password, and the secret
// holding the password.
type eventStoreLogin struct {
	user      string
	password  pulumi.StringOutput
	secretArn pulumi.StringOutput
}

// outputs are the login's name, its password as a secret, and its secret's ARN, as the component
// outputs them.
func (l eventStoreLogin) outputs() (pulumi.StringOutput, pulumi.StringOutput, pulumi.StringOutput) {
	return pulumi.String(l.user).ToStringOutput(), pulumi.ToSecret(l.password).(pulumi.StringOutput), l.secretArn
}

// eventStoreLogins are the store's four logins (eventstore.UsersXML): the schema runner's, which
// Dispatch applies the migrations as; the bus reader's; and the two read logins.
type eventStoreLogins struct {
	schema, busWriter, reader, dispatchReader eventStoreLogin
}

// newEventStoreLogins registers, for each login, <name>-<part>-password-value, a random password of
// letters and digits, and the secret <name>-<part>-password with its version
// <name>-<part>-password-version holding it.
func newEventStoreLogins(ctx *pulumi.Context, name string, tags pulumi.StringMap, child []pulumi.ResourceOption) (eventStoreLogins, error) {
	login := func(part, user, description string) (eventStoreLogin, error) {
		value, err := random.NewRandomPassword(ctx, name+"-"+part+"-password-value", &random.RandomPasswordArgs{
			Length:  pulumi.Int(eventStorePasswordLength),
			Special: pulumi.Bool(false),
		}, child...)
		if err != nil {
			return eventStoreLogin{}, err
		}
		secret, err := secretsmanager.NewSecret(ctx, name+"-"+part+"-password", &secretsmanager.SecretArgs{
			Description: pulumi.String("The password of " + user + ", " + description + ", on the event store " + name),
			Tags:        tags,
		}, child...)
		if err != nil {
			return eventStoreLogin{}, err
		}
		if _, err := secretsmanager.NewSecretVersion(ctx, name+"-"+part+"-password-version", &secretsmanager.SecretVersionArgs{
			SecretId:     secret.ID(),
			SecretString: pulumi.ToSecret(value.Result).(pulumi.StringOutput),
		}, child...); err != nil {
			return eventStoreLogin{}, err
		}
		return eventStoreLogin{user: user, password: value.Result, secretArn: secret.Arn}, nil
	}
	var l eventStoreLogins
	var err error
	if l.schema, err = login("schema", eventstore.SchemaUser, "which Dispatch applies the event schema as"); err != nil {
		return l, err
	}
	if l.busWriter, err = login("connect", eventstore.BusWriterUser, "which the bus reader inserts as"); err != nil {
		return l, err
	}
	if l.reader, err = login("read", eventstore.ReaderUser, "which the tailnet reads as"); err != nil {
		return l, err
	}
	if l.dispatchReader, err = login("dispatch", eventstore.DispatchReaderUser, "which Dispatch reads as"); err != nil {
		return l, err
	}
	return l, nil
}

// usersXML is the server's users file for the four passwords. It holds each password's SHA-256
// alone (eventstore.PasswordDigest), which cannot be turned back into 32 random letters and
// digits, so it is no secret, and the user data that holds it is not marked one: a preview shows
// whether the user data, which replaces the instance, changes.
func (l eventStoreLogins) usersXML() pulumi.StringOutput {
	users := pulumi.All(l.schema.password, l.busWriter.password, l.reader.password, l.dispatchReader.password).ApplyT(func(v []any) string {
		return eventstore.UsersXML(eventstore.Passwords{
			Schema: v[0].(string), BusWriter: v[1].(string), Reader: v[2].(string), DispatchReader: v[3].(string),
		})
	}).(pulumi.StringOutput)
	return pulumi.Unsecret(users).(pulumi.StringOutput)
}

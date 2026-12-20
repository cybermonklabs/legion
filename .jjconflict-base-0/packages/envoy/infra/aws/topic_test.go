package aws_test

import (
	"encoding/json"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

// The components that make an alarm topic when alarmTopicArn is unset.
var alarmTopicComponents = []string{"listener", "dispatch", "broker"}

// topicInputs are the inputs a row sets on each component's minimal inputs: alarmTopicEncryption,
// alarmTopicArn, Dispatch's secretDeployers and secretAdministrators, or the listener's or broker's
// administrators (admins); on Dispatch and the broker, deletionProtection false (unprotected) and
// disposable; and on the broker, metadataReaders and kmsMetadataReadsSid.
type topicInputs struct {
	encryption              string
	topicArn                pulumi.StringInput
	admins                  []string
	unprotected, disposable bool
	readers                 []string
	readersSid              string
}

// alarmTopicRun is one run of a component with its alarm topic: its children, the topic's and the
// key's logical names, the key's ARN, and the account and region the mocks answer for it.
type alarmTopicRun struct {
	children        map[string]pulumitest.Registration
	topic, key      string
	keyArn          string
	account, region string
}

// runAlarmTopic runs component's minimal inputs with in set, returning what it refused.
func runAlarmTopic(t *testing.T, component string, in topicInputs) (alarmTopicRun, error) {
	t.Helper()
	off := false
	switch component {
	case "listener":
		args := minimalListenerArgs()
		args.AlarmTopicEncryption, args.AlarmTopicArn, args.Administrators = in.encryption, in.topicArn, in.admins
		if err := args.Validate(); err != nil {
			return alarmTopicRun{}, err
		}
		return alarmTopicRun{runListenerWithRandom(t, args), "example-listener-alarms", "example-listener-alarms-key",
			"arn:example:example-listener-alarms-key", mockAccount, providerRegion}, nil
	case "dispatch":
		args := minimalDispatchArgs()
		args.AlarmTopicEncryption, args.AlarmTopicArn = in.encryption, in.topicArn
		if in.admins != nil {
			args.SecretDeployers, args.SecretAdministrators = in.admins[1:], in.admins[:1]
		}
		if in.unprotected {
			args.DeletionProtection = &off
		}
		args.Disposable = in.disposable
		children, err := runDefaultDispatch(t, args)
		return alarmTopicRun{children, "dispatch-alarms", "dispatch-alarms-key", "arn:aws:test::dispatch-alarms-key", oracleAccount, oracleRegion}, err
	default:
		args := minimalBrokerArgs()
		args.AlarmTopicEncryption, args.AlarmTopicArn, args.Administrators = in.encryption, in.topicArn, in.admins
		args.MetadataReaders, args.KmsMetadataReadsSid = in.readers, in.readersSid
		if in.unprotected {
			args.DeletionProtection = &off
		}
		args.Disposable = in.disposable
		children, err := runDefaultBroker(t, args)
		return alarmTopicRun{children, "agent-secrets-alarms", "agent-secrets-alarms-key", "arn:aws:test::agent-secrets-alarms-key",
			oracleAccount, oracleRegion}, err
	}
}

// madeTopic is runAlarmTopic that fails the test on a refusal.
func madeTopic(t *testing.T, component string, in topicInputs) alarmTopicRun {
	t.Helper()
	run, err := runAlarmTopic(t, component, in)
	require.NoError(t, err)
	return run
}

// keyStatements are the statements of the policy of the key run made, by Sid.
func keyStatements(t *testing.T, run alarmTopicRun) map[string]map[string]any {
	t.Helper()
	var policy struct{ Statement []map[string]any }
	require.NoError(t, json.Unmarshal([]byte(inputsOf(t, run.children, run.key)["policy"].(string)), &policy))
	statements := map[string]map[string]any{}
	for _, s := range policy.Statement {
		statements[s["Sid"].(string)] = s
	}
	return statements
}

// principalArns is the aws:PrincipalArn list under op in statement's condition.
func principalArns(statement map[string]any, op string) any {
	return statement["Condition"].(map[string]any)[op].(map[string]any)["aws:PrincipalArn"]
}

// A made topic is encrypted under a key the component makes, whose policy lets the account's
// CloudWatch alarms publish to it: kms:GenerateDataKey* and kms:Decrypt, which the AWS-managed
// alias/aws/sns key does not grant CloudWatch. The deny of every other principal leaves CloudWatch
// out: its requests carry a principal ARN, and in the sandbox the deny without that exception
// refused every publish ("CloudWatch Alarms does not have authorization to access the SNS topic
// encryption key"). Control: drop the grant from the key's policy.
func TestAlarmTopicKeyLetsCloudWatchPublish(t *testing.T) {
	for _, component := range alarmTopicComponents {
		t.Run(component, func(t *testing.T) {
			run := madeTopic(t, component, topicInputs{})
			requireRegistered(t, run.children, kmsKeyType, run.key)
			require.Equal(t, run.keyArn, inputsOf(t, run.children, run.topic)["kmsMasterKeyId"])
			require.Equal(t, true, inputsOf(t, run.children, run.key)["enableKeyRotation"])
			require.Equal(t, map[string]any{
				"Sid": "CloudWatchAlarmsPublish", "Effect": "Allow",
				"Principal": map[string]any{"Service": "cloudwatch.amazonaws.com"},
				"Action":    []any{"kms:GenerateDataKey*", "kms:Decrypt"}, "Resource": "*",
				"Condition": map[string]any{
					"StringEquals": map[string]any{"aws:SourceAccount": run.account},
					"ArnLike":      map[string]any{"aws:SourceArn": "arn:aws:cloudwatch:" + run.region + ":" + run.account + ":alarm:*"},
				},
			}, keyStatements(t, run)["CloudWatchAlarmsPublish"])
			require.Equal(t, map[string]any{"aws:PrincipalServiceName": "cloudwatch.amazonaws.com"},
				keyStatements(t, run)["DenyEveryoneElse"]["Condition"].(map[string]any)["StringNotEquals"])
		})
	}
}

// The key's administrators are the component's, or the applying identity when none are named.
func TestAlarmTopicKeyAdministrators(t *testing.T) {
	admins := []string{"arn:aws:iam::000000000000:role/example-admin", "arn:aws:iam::000000000000:role/example-deployer"}
	for _, row := range []struct {
		component string
		in        topicInputs
		want      []string
	}{
		{"listener", topicInputs{}, callerPatterns(mockAccount, "example-applier")},
		{"dispatch", topicInputs{admins: admins}, admins},
		{"broker", topicInputs{admins: admins[:1]}, admins[:1]},
	} {
		t.Run(row.component, func(t *testing.T) {
			statements := keyStatements(t, madeTopic(t, row.component, row.in))
			want := make([]any, len(row.want))
			for i, a := range row.want {
				want[i] = a
			}
			require.Equal(t, want, principalArns(statements["AgentSecretsAdministrators"], "ArnLike"))
			require.Equal(t, want, principalArns(statements["DenyEveryoneElse"], "ArnNotLike"))
			require.Len(t, statements, 3, "administrators, CloudWatch and the deny, nothing else")
		})
	}
}

// The broker's metadataReaders describe every key it makes, the alarm topic's among them: the key's
// root statement admits its administrators alone, so no IAM policy can grant the read. Control:
// build the alarm key's policy without the broker's readers.
func TestAlarmTopicBrokerKeyAdmitsMetadataReaders(t *testing.T) {
	readers := []string{"arn:aws:iam::000000000000:role/example-reader"}
	for _, row := range []struct{ name, sid, want string }{
		{"default statement id", "", "MetadataReads"},
		{"named statement id", "ExampleReads", "ExampleReads"},
	} {
		t.Run(row.name, func(t *testing.T) {
			statements := keyStatements(t, madeTopic(t, "broker", topicInputs{readers: readers, readersSid: row.sid}))
			require.Equal(t, map[string]any{
				"Sid": row.want, "Effect": "Allow",
				"Principal": map[string]any{"AWS": "arn:aws:iam::" + oracleAccount + ":root"},
				"Action":    []any{"kms:DescribeKey", "kms:GetKeyPolicy", "kms:GetKeyRotationStatus", "kms:ListResourceTags"},
				"Resource":  "*",
				"Condition": map[string]any{"ArnLike": map[string]any{"aws:PrincipalArn": []any{readers[0]}}},
			}, statements[row.want])
			require.Len(t, statements, 4, "administrators, CloudWatch, the metadata reads and the deny")
		})
	}
}

func TestAlarmTopicListenerNamedAdministrators(t *testing.T) {
	admins := []string{"arn:aws:iam::000000000000:role/team/*", "arn:aws:iam::000000000000:role/deployer"}
	statements := keyStatements(t, madeTopic(t, "listener", topicInputs{admins: admins}))
	require.Equal(t, []any{admins[0], admins[1]}, principalArns(statements["AgentSecretsAdministrators"], "ArnLike"))
	require.NotContains(t, principalArns(statements["AgentSecretsAdministrators"], "ArnLike"), callerPatterns(mockAccount, "example-applier")[0])
	require.Equal(t, []any{admins[0], admins[1]}, principalArns(statements["DenyEveryoneElse"], "ArnNotLike"))
}

func TestAlarmTopicListenerRefusesInvalidAdministrators(t *testing.T) {
	for _, value := range []string{"", "not-an-arn", " arn:aws:iam::000000000000:role/admin"} {
		t.Run(value, func(t *testing.T) {
			args := minimalListenerArgs()
			args.Administrators = []string{value}
			requireInputError(t, args.Validate(), "administrators[0]")
		})
	}
}

func TestAlarmTopicListenerRefusesAdministratorsWithoutMadeKey(t *testing.T) {
	for _, row := range []struct {
		name       string
		encryption string
		topic      pulumi.StringInput
		admins     []string
	}{
		{"named topic", "", pulumi.String(alarmTopicArn), []string{"arn:aws:iam::000000000000:role/admin"}},
		{"unencrypted topic", "none", nil, []string{"arn:aws:iam::000000000000:role/admin"}},
		{"explicit empty list with named topic", "", pulumi.String(alarmTopicArn), []string{}},
		{"explicit empty list with unencrypted topic", "none", nil, []string{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := minimalListenerArgs()
			args.AlarmTopicEncryption, args.AlarmTopicArn, args.Administrators = row.encryption, row.topic, row.admins
			requireInputError(t, args.Validate(), "administrators")
		})
	}
}

// When both inputs are invalid, the missing key is reported before an administrator's ARN.
func TestAlarmTopicListenerNoKeyRefusalPrecedesInvalidAdministrator(t *testing.T) {
	for _, row := range []struct{ name, encryption string }{{"unencrypted topic", "none"}, {"named topic", ""}} {
		t.Run(row.name, func(t *testing.T) {
			args := minimalListenerArgs()
			args.Administrators = []string{"not-an-arn"}
			if row.encryption == "none" {
				args.AlarmTopicEncryption = row.encryption
			} else {
				args.AlarmTopicArn = pulumi.String(alarmTopicArn)
			}
			err := args.Validate()
			requireInputError(t, err, "administrators")
			require.ErrorContains(t, err, "unset administrators")
		})
	}
}

func TestAlarmTopicListenerRefusalOrder(t *testing.T) {
	args := minimalListenerArgs()
	args.Webhooks = []string{"github", "slack"}
	args.AlarmTopicEncryption = "invalid"
	requireInputError(t, args.Validate(), "githubWebhookSecretArn")
}

func TestBrokerRefusesSeedsInNewStringInputs(t *testing.T) {
	for _, input := range []string{"databaseClientImage", "alarmTopicEncryption"} {
		t.Run(input, func(t *testing.T) {
			args := minimalBrokerArgs()
			if input == "databaseClientImage" {
				args.DatabaseClientImage = testSeed
			} else {
				args.AlarmTopicEncryption = testSeed
			}
			_, err := runDefaultBroker(t, args)
			require.ErrorContains(t, err, input+" holds an nkey seed")
			require.NotContains(t, err.Error(), testSeed)
		})
	}
}

// callerPatterns are the administrator patterns of the identity applying as role in account.
func callerPatterns(account, role string) []string {
	return []string{
		"arn:aws:iam::" + account + ":role/" + role, "arn:aws:iam::" + account + ":role/*/" + role,
		"arn:aws:sts::" + account + ":assumed-role/" + role + "/*",
	}
}

// The key is kept as each component keeps its other keys: Dispatch's and the broker's protected
// under deletionProtection and kept on removal unless disposable, each input on its own; the
// listener's, which has neither input, protected and kept on removal. Control: take protect from
// disposable, or retain from deletionProtection.
func TestAlarmTopicKeyIsKeptAsTheComponentsKeys(t *testing.T) {
	for _, component := range alarmTopicComponents {
		t.Run(component, func(t *testing.T) {
			run := madeTopic(t, component, topicInputs{})
			require.True(t, run.children[run.key].RPC.GetProtect())
			require.True(t, run.children[run.key].RPC.GetRetainOnDelete())
			require.Equal(t, 30.0, inputsOf(t, run.children, run.key)["deletionWindowInDays"])
		})
	}
	for _, component := range []string{"dispatch", "broker"} {
		for _, row := range []struct {
			name            string
			in              topicInputs
			protect, retain bool
			window          float64
		}{
			{"unprotected and disposable", topicInputs{unprotected: true, disposable: true}, false, false, 7},
			{"unprotected and kept", topicInputs{unprotected: true}, false, true, 30},
			{"protected and disposable", topicInputs{disposable: true}, true, false, 7},
		} {
			t.Run(component+" "+row.name, func(t *testing.T) {
				run := madeTopic(t, component, row.in)
				require.Equal(t, row.protect, run.children[run.key].RPC.GetProtect())
				require.Equal(t, row.retain, run.children[run.key].RPC.GetRetainOnDelete())
				require.Equal(t, row.window, inputsOf(t, run.children, run.key)["deletionWindowInDays"])
			})
		}
	}
}

// alarmTopicEncryption: "none" keeps today's topic: no key, and the topic's inputs its tags alone.
func TestAlarmTopicEncryptionNoneMakesNoKey(t *testing.T) {
	for _, component := range alarmTopicComponents {
		t.Run(component, func(t *testing.T) {
			run := madeTopic(t, component, topicInputs{encryption: "none"})
			require.NotContains(t, run.children, run.key)
			require.Equal(t, map[string]any{"tags": inputsOf(t, run.children, run.topic)["tags"]}, inputsOf(t, run.children, run.topic))
		})
	}
}

// alarmTopicEncryption configures the topic the component makes: beside alarmTopicArn it is
// refused, and so is a value other than key or none, each naming the input.
func TestAlarmTopicEncryptionRefusals(t *testing.T) {
	for _, component := range alarmTopicComponents {
		for _, row := range []struct {
			name string
			in   topicInputs
		}{
			{"none beside alarmTopicArn", topicInputs{encryption: "none", topicArn: pulumi.String(alarmTopicArn)}},
			{"key beside alarmTopicArn", topicInputs{encryption: "key", topicArn: pulumi.String(alarmTopicArn)}},
			{"another value", topicInputs{encryption: "aws-managed"}},
		} {
			t.Run(component+"/"+row.name, func(t *testing.T) {
				_, err := runAlarmTopic(t, component, row.in)
				requireInputError(t, err, "alarmTopicEncryption")
			})
		}
	}
}

// With alarmTopicArn the component makes neither a topic nor a key, and "key" is the default.
func TestAlarmTopicArnMakesNoKey(t *testing.T) {
	for _, component := range alarmTopicComponents {
		t.Run(component, func(t *testing.T) {
			run := madeTopic(t, component, topicInputs{topicArn: pulumi.String(alarmTopicArn)})
			require.NotContains(t, run.children, run.key)
			require.NotContains(t, run.children, run.topic)
			keyed := madeTopic(t, component, topicInputs{encryption: "key"})
			require.Contains(t, keyed.children, keyed.key)
		})
	}
}

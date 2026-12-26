package main

import "testing"

// TestReadJUnitAcceptsWriterReports checks the outcome of each real-writer report shape.
// The Bazel fallback adds duration beside time: https://github.com/bazelbuild/bazel/blob/8.9.0/tools/test/generate-xml.sh
func TestReadJUnitAcceptsWriterReports(t *testing.T) {
	for _, row := range []struct {
		name, want, xml string
	}{
		{"bazel_fallback_pass", "PASSED", `<?xml version="1.0" encoding="UTF-8"?>
<testsuites>
  <testsuite name="pkg/a_test" tests="1" failures="0" errors="0">
    <properties>
      <property name="bazel.xml.generator" value="fallback"/>
      <property name="bazel.test.status" value="PASSED"/>
    </properties>
    <testcase name="pkg/a_test" classname="" status="run" duration="3" time="3"></testcase>
      <system-out>
<![CDATA[log text]]>
      </system-out>
    </testsuite>
</testsuites>`},
		{"bazel_fallback_no_duration", "PASSED", `<?xml version="1.0" encoding="UTF-8"?>
<testsuites>
  <testsuite name="pkg/a_test" tests="1" failures="0" errors="0">
    <properties>
      <property name="bazel.xml.generator" value="fallback"/>
      <property name="bazel.test.status" value="PASSED"/>
    </properties>
    <testcase name="pkg/a_test" classname="" status="run" time="3"></testcase>
      <system-out>
<![CDATA[log text]]>
      </system-out>
    </testsuite>
</testsuites>`},
		{"bazel_fallback_fail", "FAILED", `<?xml version="1.0" encoding="UTF-8"?>
<testsuites>
  <testsuite name="pkg/a_test" tests="1" failures="0" errors="1">
    <testcase name="pkg/a_test" classname="" status="run" duration="3" time="3"><error message="exited with error code 1"></error></testcase>
    </testsuite>
</testsuites>`},
		{"bazel_fallback_timeout", "FAILED", `<testsuites><testsuite name="pkg/a_test" tests="1" failures="0" errors="1"><testcase name="pkg/a_test" classname="" status="run" duration="60" time="60"><error message="timed out" type="timeout"></error></testcase></testsuite></testsuites>`},
		{"bazel_fallback_sharded", "PASSED", `<testsuites><testsuite name="pkg/a_test_shard_1/2" tests="1" failures="0" errors="0"><testcase name="pkg/a_test_shard_1/2" classname="" status="run" duration="0" time="0"></testcase></testsuite></testsuites>`},
		{"gtest_pass", "PASSED", `<?xml version="1.0" encoding="UTF-8"?><testsuites tests="1" failures="0" disabled="0" errors="0" time="0.01" timestamp="2026-12-25T00:00:00" name="AllTests"><testsuite name="S" tests="1" failures="0" disabled="0" skipped="0" errors="0" time="0.01" timestamp="2026-12-25T00:00:00"><testcase name="t" file="a.cc" line="7" status="run" result="completed" time="0.01" timestamp="2026-12-25T00:00:00" classname="S"/></testsuite></testsuites>`},
		{"gtest_disabled", "SKIPPED", `<testsuites><testsuite name="S" tests="1" disabled="1"><testcase name="DISABLED_t" file="a.cc" line="7" status="notrun" result="suppressed" time="0" classname="S"/></testsuite></testsuites>`},
		{"gtest_skip", "SKIPPED", `<testsuites><testsuite name="S" tests="1"><testcase name="t" status="run" result="skipped" time="0" classname="S"><skipped message="why"/></testcase></testsuite></testsuites>`},
		{"gtest_param", "PASSED", `<testsuites><testsuite name="S/P" tests="1"><testcase name="t/0" value_param="42" type_param="int" status="run" result="completed" time="0" classname="S/P"/></testsuite></testsuites>`},
		{"gtest_failure", "FAILED", `<testsuites><testsuite name="S" tests="1" failures="1"><testcase name="t" status="run" result="completed" time="0" classname="S"><failure message="a.cc:7&#10;Expected equality" type=""><![CDATA[a.cc:7]]></failure></testcase></testsuite></testsuites>`},
		{"rules_go_pass", "PASSED", `<?xml version="1.0" encoding="UTF-8"?><testsuites><testsuite name="pkg" tests="1" errors="0" failures="0" skipped="0"><testcase name="TestA" classname="pkg" time="0.01"></testcase></testsuite></testsuites>`},
		{"rules_go_skip", "SKIPPED", `<testsuites><testsuite name="pkg" tests="1" skipped="1"><testcase name="TestA" classname="pkg" time="0.00"><skipped></skipped></testcase></testsuite></testsuites>`},
		{"rules_go_fail", "FAILED", `<testsuites><testsuite name="pkg" tests="1" failures="1"><testcase name="TestA" classname="pkg" time="0.00"><failure message="Failed"><![CDATA[a_test.go:7: boom]]></failure></testcase></testsuite></testsuites>`},
		{"bun_nested_suites", "PASSED", `<?xml version="1.0" encoding="UTF-8"?><testsuites name="bun test" tests="1" assertions="2" failures="0" skipped="0" time="0.1"><testsuite name="src/a.test.ts" tests="1" failures="0" skipped="0" time="0.05"><testsuite name="describe block" tests="1"><testcase name="does a thing" classname="src/a.test.ts" file="src/a.test.ts" line="12" time="0.004" assertions="2"/></testsuite></testsuite></testsuites>`},
		{"bun_skip", "SKIPPED", `<testsuites name="bun test" tests="1"><testsuite name="src/a.test.ts"><testcase name="later" classname="src/a.test.ts" file="src/a.test.ts" line="20" time="0"><skipped/></testcase></testsuite></testsuites>`},
		{"playwright_pass", "PASSED", `<testsuites id="" name="" tests="1" failures="0" skipped="0" errors="0" time="2"><testsuite name="a.spec.ts" timestamp="2026-12-25T00:00:00.000Z" hostname="chromium" tests="1" failures="0" skipped="0" time="2" errors="0"><testcase name="a thing works" classname="chromium &gt; a.spec.ts" time="2"><system-out><![CDATA[trace]]></system-out></testcase></testsuite></testsuites>`},
		{"playwright_fail", "FAILED", `<testsuites tests="1" failures="1"><testsuite name="a.spec.ts" tests="1" failures="1"><testcase name="a thing works" classname="chromium &gt; a.spec.ts" time="2"><failure message="a.spec.ts:7:1 a thing works" type="FAILURE"><![CDATA[Error: expect failed]]></failure></testcase></testsuite></testsuites>`},
		// Playwright 1.67.0-next includeRetries uses Surefire-style history with per-attempt time.
		// https://github.com/microsoft/playwright/blob/d74760e6110eb759716911078d3d76b860a040bf/tests/playwright-test/reporter-junit.spec.ts#L727
		{"playwright_recovered_retry", "PASSED", `<testsuites tests="1" failures="0"><testsuite name="a.test.js" tests="1" failures="0"><testcase name="one" classname="a.test.js" time="0.01"><system-out><![CDATA[passed on retry]]></system-out><flakyFailure message="assertion" type="FAILURE" time="0.02"><stackTrace><![CDATA[assertion]]></stackTrace></flakyFailure><flakyFailure message="assertion" type="FAILURE" time="0.01"><stackTrace><![CDATA[assertion]]></stackTrace></flakyFailure></testcase></testsuite></testsuites>`},
		{"playwright_exhausted_retry", "FAILED", `<testsuites tests="1" failures="1"><testsuite name="a.test.js" tests="1" failures="1"><testcase name="one" classname="a.test.js" time="0.02"><rerunFailure message="assertion" type="FAILURE" time="0.01"><stackTrace><![CDATA[assertion]]></stackTrace></rerunFailure><failure message="assertion" type="FAILURE"><![CDATA[first attempt]]></failure></testcase></testsuite></testsuites>`},
		{"pytest_skip", "SKIPPED", `<?xml version="1.0" encoding="utf-8"?><testsuites><testsuite name="pytest" errors="0" failures="0" skipped="1" tests="1" time="0.01" timestamp="2026-12-25T00:00:00" hostname="h"><testcase classname="t_mod" name="test_a" time="0.001"><skipped type="pytest.skip" message="why">a.py:3: why</skipped></testcase></testsuite></testsuites>`},
		{"pytest_pass_properties", "PASSED", `<testsuites><testsuite name="pytest" tests="1"><testcase classname="t_mod" name="test_a" time="0.001"><properties><property name="marker" value="slow"/></properties></testcase></testsuite></testsuites>`},
		{"pytest_tracking_attribute", "PASSED", `<?xml version="1.0" encoding="utf-8"?><testsuites name="pytest tests"><testsuite name="pytest" errors="0" failures="0" skipped="0" tests="1" time="0.017" timestamp="2026-12-26T07:29:17.537214+00:00" hostname="example.invalid"><testcase classname="test_ticket" name="test_ticket" file="test_ticket.py" line="0" xmlns:tracking="urn:review:ticket-tracking" tracking:status="open" time="0.008" /></testsuite></testsuites>`},
		{"surefire_pass", "PASSED", `<testsuite name="S" time="0.1" tests="1" errors="0" skipped="0" failures="0"><properties><property name="java.version" value="21"/></properties><testcase name="t" classname="S" time="0.01"><system-out><![CDATA[out]]></system-out></testcase></testsuite>`},
		// Surefire 3.5.4: https://maven.apache.org/components/surefire-archives/surefire-3.5.4/maven-surefire-plugin/examples/rerun-failing-tests.html
		{"surefire_grouped_pass", "PASSED", `<?xml version="1.0" encoding="UTF-8"?>
<testsuite xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xsi:noNamespaceSchemaLocation="https://maven.apache.org/surefire/maven-surefire-plugin/xsd/surefire-test-report-3.0.xsd" version="3.0.2" name="example.GroupTest" time="0.01" tests="1" errors="0" skipped="0" failures="0">
  <testcase name="groupedCase" group="smoke" classname="example.GroupTest" time="0.01"/>
</testsuite>`},
		{"surefire_recovered_failure", "PASSED", `<testsuite name="S" tests="1" failures="0" errors="0"><testcase name="t" classname="S" time="0.1"><flakyFailure message="assertion" type="java.lang.AssertionError"><stackTrace>first attempt</stackTrace><system-out>first attempt output</system-out></flakyFailure><system-out>success</system-out></testcase></testsuite>`},
		{"surefire_recovered_error", "PASSED", `<testsuite name="S" tests="1" failures="0" errors="0"><testcase name="t" classname="S" time="0.1"><flakyError message="exception" type="java.lang.RuntimeException"><stackTrace>first attempt</stackTrace><system-err>first attempt error</system-err></flakyError></testcase></testsuite>`},
		{"surefire_exhausted_failures", "FAILED", `<testsuite name="S" tests="1" failures="1" errors="0"><testcase name="t" classname="S" time="0.1"><failure message="assertion" type="java.lang.AssertionError">first attempt</failure><rerunFailure message="assertion" type="java.lang.AssertionError"><stackTrace>second attempt</stackTrace><system-out>second attempt output</system-out></rerunFailure></testcase></testsuite>`},
		{"surefire_exhausted_errors", "FAILED", `<testsuite name="S" tests="1" failures="0" errors="1"><testcase name="t" classname="S" time="0.1"><error message="exception" type="java.lang.RuntimeException">first attempt</error><rerunError message="exception" type="java.lang.RuntimeException"><stackTrace>second attempt</stackTrace><system-err>second attempt error</system-err></rerunError></testcase></testsuite>`},
		{"jest_junit_pass", "PASSED", `<testsuites name="jest tests" tests="1" failures="0" time="1"><testsuite name="suite" errors="0" failures="0" skipped="0" timestamp="2026-12-25T00:00:00" time="1" tests="1"><testcase classname="a b" name="a b" time="0.1"></testcase></testsuite></testsuites>`},
	} {
		got, err := readJUnit([]byte(row.xml))
		switch {
		case err != nil:
			t.Errorf("%-28s want %-8s REFUSED  %v", row.name, row.want, err)
		case len(got) != 1:
			t.Errorf("%-28s want %-8s got %d cases", row.name, row.want, len(got))
		case got[0].Status != row.want:
			t.Errorf("%-28s want %-8s got %s", row.name, row.want, got[0].Status)
		default:
			t.Logf("%-28s want %-8s got %s", row.name, row.want, got[0].Status)
		}
	}
}

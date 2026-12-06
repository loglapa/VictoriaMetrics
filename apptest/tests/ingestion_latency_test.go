package tests

import (
	"net/http"
	"testing"

	"github.com/VictoriaMetrics/VictoriaMetrics/apptest"
)

func TestClusterIngestionLatency(t *testing.T) {
	for _, mode := range []struct {
		name  string
		value string
	}{
		{"default", ""},
		{"disabled", "false"},
		{"enabled", "true"},
	} {
		t.Run(mode.name, func(t *testing.T) {
			tc := apptest.NewTestCase(t)
			defer tc.Stop()
			var flags []string
			if mode.value != "" {
				flags = append(flags, "-metrics.enableIngestionRequestDuration="+mode.value)
			}
			enabled := mode.value == "true"

			vmstorage := tc.MustStartVmstorage("vmstorage", []string{
				"-storageDataPath=" + tc.Dir() + "/vmstorage",
			})
			vminsert := tc.MustStartVminsert("vminsert", append([]string{
				"-storageNode=" + vmstorage.VminsertAddr(),
			}, flags...))
			defer tc.StopApp("vminsert")

			t.Run("vminsert", func(t *testing.T) {
				testIngestionLatency(t, tc.Client(), vminsert, "vminsert", "vm", enabled, true, "/insert/17", "/insert/23")
				if got := vminsert.GetIntMetric(t, "vminsert_request_duration_seconds_count "); got < 8 {
					t.Errorf("legacy aggregate duration count = %d, want at least 8", got)
				}
			})
			vmagent := tc.MustStartDefaultRWVmagent("vmagent", append([]string{
				"-remoteWrite.url=http://" + vminsert.HTTPAddr() + "/insert/17/prometheus/api/v1/write",
				"-enableMultitenantHandlers",
			}, flags...))
			defer tc.StopApp("vmagent")

			t.Run("vmagent", func(t *testing.T) {
				testIngestionLatency(t, tc.Client(), vmagent, "vmagent", "vmagent", enabled, false, "", "/insert/17")
			})
		})
	}
}

type ingestionMetricsApp interface {
	HTTPAddr() string
	GetIntMetric(t *testing.T, metricName string) int
	GetMetricsByPrefix(t *testing.T, prefix string) []float64
}

func testIngestionLatency(t *testing.T, client *apptest.Client, app ingestionMetricsApp, durationPrefix, counterPrefix string, enabled, cluster bool, prefixes ...string) {
	t.Helper()
	metric := durationPrefix + "_http_request_duration_seconds"
	for _, prefix := range prefixes {
		url := "http://" + app.HTTPAddr() + prefix
		post := func(path, data string, headers http.Header, wantStatus int) {
			t.Helper()
			body, status := client.Post(t, url+path, []byte(data), headers)
			if status != wantStatus {
				t.Fatalf("POST %s returned %d, want %d: %s", path, status, wantStatus, body)
			}
		}

		post("/prometheus/api/v1/import/prometheus/metrics/job/latency_test", "latency_test 1\n", nil, http.StatusOK)
		post("/influx/api/v2/write", "latency_test value=1\n", nil, http.StatusNoContent)
		post("/influx/write", "invalid gzip body", http.Header{"Content-Encoding": {"gzip"}}, http.StatusBadRequest)
		if body, status := client.Get(t, url+"/influx/health", nil); status != http.StatusOK {
			t.Fatalf("GET /influx/health returned %d, want 200: %s", status, body)
		}
	}

	prometheusPath := "/api/v1/import/prometheus"
	influxPath := "/influx/write"
	if cluster {
		prometheusPath = "/insert/{}/prometheus" + prometheusPath
		influxPath = "/insert/{}" + influxPath
	}
	checkCount := func(name string, want int) {
		t.Helper()
		if got := app.GetIntMetric(t, name+" "); got != want {
			t.Errorf("%s = %d, want %d", name, got, want)
		}
	}
	prometheusLabels := `{path="` + prometheusPath + `", protocol="prometheusimport"}`
	influxLabels := `{path="` + influxPath + `", protocol="influx"}`
	checkCount(counterPrefix+"_http_requests_total"+prometheusLabels, len(prefixes))
	checkCount(counterPrefix+"_http_requests_total"+influxLabels, 2*len(prefixes))
	checkCount(counterPrefix+"_http_request_errors_total"+influxLabels, len(prefixes))

	if !enabled {
		if samples := app.GetMetricsByPrefix(t, metric); len(samples) != 0 {
			t.Errorf("got %d samples from %s with duration metrics disabled, want none", len(samples), metric)
		}
		return
	}

	checkCount(metric+"_count"+prometheusLabels, len(prefixes))
	checkCount(metric+"_count"+influxLabels, 2*len(prefixes))

	counts := app.GetMetricsByPrefix(t, metric+"_count")
	if len(counts) != 2 {
		t.Errorf("got %d ingestion histogram label sets, want 2", len(counts))
	}
}

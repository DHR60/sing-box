package daemon_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/sagernet/sing-box/daemon"
	"github.com/sagernet/sing-box/include"

	"github.com/stretchr/testify/require"
)

func TestURLTestConfig(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	startedService := daemon.NewStartedService(daemon.ServiceOptions{Context: include.Context(context.Background())})
	testCases := []struct {
		name   string
		config string
	}{
		{"config", `{"outbounds":[{"type":"direct","tag":"direct"}]}`},
		{"outbound", `{"type":"direct","tag":"direct"}`},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			response, err := startedService.URLTestConfig(context.Background(), &daemon.URLTestConfigRequest{
				Config:    testCase.config,
				Link:      server.URL,
				TimeoutMs: 5000,
			})
			require.NoError(t, err)
			require.GreaterOrEqual(t, response.LatencyMs, int32(0))
		})
	}
}

func TestURLTestConfigCacheFile(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	initialRuleSet := filepath.Join(t.TempDir(), "initial.json")
	err := os.WriteFile(initialRuleSet, []byte(`{"version":1,"rules":[{"domain_suffix":["example.com"]}]}`), 0o600)
	require.NoError(t, err)

	// A remote rule-set with initial_path requires a cache file, so the test
	// instance must provide a private one instead of dropping the cache file.
	config := fmt.Sprintf(`{
		"experimental": {"cache_file": {"enabled": true}},
		"route": {
			"rule_set": [{
				"type": "remote",
				"tag": "test",
				"format": "source",
				"url": "https://example.invalid/rule-set.json",
				"initial_path": %q,
				"update_interval": "1d"
			}]
		},
		"outbounds": [{"type": "direct", "tag": "direct"}]
	}`, initialRuleSet)

	startedService := daemon.NewStartedService(daemon.ServiceOptions{Context: include.Context(context.Background())})
	response, err := startedService.URLTestConfig(context.Background(), &daemon.URLTestConfigRequest{
		Config:    config,
		Link:      server.URL,
		TimeoutMs: 5000,
	})
	require.NoError(t, err)
	require.GreaterOrEqual(t, response.LatencyMs, int32(0))

	content, err := os.ReadFile(initialRuleSet)
	require.NoError(t, err)
	require.Contains(t, string(content), "example.com")
}

func TestURLTestConfigInvalidConfig(t *testing.T) {
	startedService := daemon.NewStartedService(daemon.ServiceOptions{Context: include.Context(context.Background())})
	_, err := startedService.URLTestConfig(context.Background(), &daemon.URLTestConfigRequest{
		Config:    "{",
		Link:      "http://127.0.0.1:1",
		TimeoutMs: 1000,
	})
	require.Error(t, err)
}

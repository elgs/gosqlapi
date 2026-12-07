package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/elgs/gosqlapi/internal/openapi"
)

func TestCLI_Commands(t *testing.T) {
	t.Parallel()

	cfgPath := filepath.Join("..", "..", "gosqlapi.yaml")

	t.Run("version subcommand", func(t *testing.T) {
		t.Parallel()

		var out bytes.Buffer
		cmd := newRootCmd()
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"version"})

		require.NoError(t, cmd.Execute())
		assert.Contains(t, out.String(), "gosqlapi version")
	})

	t.Run("validate subcommand", func(t *testing.T) {
		t.Parallel()

		var out bytes.Buffer
		cmd := newRootCmd()
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"validate", "-c", cfgPath})

		require.NoError(t, cmd.Execute())
		assert.Contains(t, out.String(), "configuration is valid")
	})

	t.Run("openapi json subcommand", func(t *testing.T) {
		t.Parallel()

		var out bytes.Buffer
		cmd := newRootCmd()
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"openapi", "-c", cfgPath, "--format", "json"})

		require.NoError(t, cmd.Execute())

		var spec openapi.Spec
		require.NoError(t, json.Unmarshal(out.Bytes(), &spec))
		assert.Equal(t, "3.0.3", spec.OpenAPI)
		assert.Contains(t, spec.Paths, "/test_db/test_table")
	})

	t.Run("openapi yaml subcommand", func(t *testing.T) {
		t.Parallel()

		var out bytes.Buffer
		cmd := newRootCmd()
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"openapi", "-c", cfgPath, "--format", "yaml"})

		require.NoError(t, cmd.Execute())
		assert.Contains(t, out.String(), "openapi: 3.0.3")
	})

	t.Run("validate with otel flags", func(t *testing.T) {
		t.Parallel()

		var out bytes.Buffer
		cmd := newRootCmd()
		cmd.SetOut(&out)
		cmd.SetArgs([]string{
			"validate", "-c", cfgPath,
			"--otel-enabled",
			"--otel-protocol", "http",
			"--otel-endpoint", "http://localhost:4318",
			"--otel-service-name", "gosqlapi-cli-test",
			"--otel-insecure",
		})

		require.NoError(t, cmd.Execute())
		assert.Contains(t, out.String(), "configuration is valid")
	})

	t.Run("validate with invalid otel protocol fails", func(t *testing.T) {
		t.Parallel()

		cmd := newRootCmd()
		cmd.SetArgs([]string{"validate", "-c", cfgPath, "--otel-protocol", "invalid"})
		require.Error(t, cmd.Execute())
	})
}

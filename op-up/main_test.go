package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/ethereum-optimism/optimism/op-devstack/sysgo"
	"github.com/ethereum-optimism/optimism/op-service/eth"
	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/stretchr/testify/require"
)

func TestPresetsCommand(t *testing.T) {
	var stdout bytes.Buffer
	err := run(context.Background(), []string{"op-up", "presets"}, &stdout, io.Discard)
	require.NoError(t, err)
	require.Contains(t, stdout.String(), "minimal")
	require.Contains(t, stdout.String(), "interop")
	require.Contains(t, stdout.String(), "flashblocks")
}

func TestPresetAliases(t *testing.T) {
	spec, err := resolvePreset("two_l2_interop")
	require.NoError(t, err)
	require.Equal(t, "interop", spec.Name)

	spec, err = resolvePreset("multi-node")
	require.NoError(t, err)
	require.Equal(t, "multinode", spec.Name)
}

func TestUnknownPresetFailsBeforeStarting(t *testing.T) {
	err := run(context.Background(), []string{"op-up", "--dir", t.TempDir(), "--preset", "does-not-exist"}, io.Discard, io.Discard)
	require.ErrorContains(t, err, "unknown preset")
}

func TestGlobalFlagsApplyToUpCommand(t *testing.T) {
	err := run(context.Background(), []string{"op-up", "--preset", "does-not-exist", "up", "--l2-el-kind", "definitely-invalid"}, io.Discard, io.Discard)
	require.ErrorContains(t, err, "unknown preset")
	require.NotContains(t, err.Error(), "unsupported L2 EL kind")
}

func TestInteropCannotOverridePositionalPreset(t *testing.T) {
	err := run(context.Background(), []string{"op-up", "up", "--interop", "two-l2"}, io.Discard, io.Discard)
	require.ErrorContains(t, err, "--interop cannot be combined with preset argument two-l2")
}

func TestRuntimeFlagsBeforePresetAreParsed(t *testing.T) {
	err := run(context.Background(), []string{"op-up", "up", "--l2-el-kind", "definitely-invalid", "minimal"}, io.Discard, io.Discard)
	require.ErrorContains(t, err, "unsupported L2 EL kind")
}

func TestTempDirIncludesPresetName(t *testing.T) {
	tempRoot := t.TempDir()
	tt := newTestingT(context.Background(), io.Discard, tempRoot, "op-up-interop")
	defer tt.doCleanup()

	dir := tt.TempDir()
	require.DirExists(t, dir)
	require.Contains(t, filepath.Base(dir), "op-up-interop-")
}

func TestTempDirWithPrefixIncludesPresetAndServiceName(t *testing.T) {
	tempRoot := t.TempDir()
	tt := newTestingT(context.Background(), io.Discard, tempRoot, "op-up-interop")
	defer tt.doCleanup()

	dir := tt.TempDirWithPrefix("l2-el-sequencer-901")
	require.DirExists(t, dir)
	require.Contains(t, filepath.Base(dir), "op-up-interop-l2-el-sequencer-901-")
}

func TestSmokeInteropRequiresRPCFlags(t *testing.T) {
	err := run(context.Background(), []string{"op-up", "smoke-interop", "identity"}, io.Discard, io.Discard)
	require.ErrorContains(t, err, "provide --l2a-rpc and --l2b-rpc")
}

func TestLocalEndpointsUseRandomPortsByDefault(t *testing.T) {
	devnet := &runningDevnet{
		L1CL: &devnetEndpoint{
			Name:      "L1 Beacon",
			Layer:     "HTTP",
			ChainID:   eth.ChainIDFromUInt64(900),
			DirectURL: "http://127.0.0.1:12345",
		},
		L2ELs: []*devnetEndpoint{{
			Name:    "L2",
			Layer:   "EL",
			ChainID: eth.ChainIDFromUInt64(901),
		}},
		Services: []*devnetEndpoint{{
			Name:       "Aux RPC",
			Layer:      "RPC",
			ChainLabel: "shared",
		}},
	}

	endpoints, err := devnet.localEndpoints()
	require.NoError(t, err)
	defer closeLocalEndpointListeners(endpoints)
	require.Len(t, endpoints, 3)

	for _, endpoint := range endpoints {
		if endpoint.DirectURL != "" {
			require.Nil(t, endpoint.Listener)
			require.Equal(t, endpoint.DirectURL, endpoint.LocalURL)
			continue
		}
		boundPort := uint(endpoint.Listener.Addr().(*net.TCPAddr).Port)
		require.NotZero(t, boundPort)
		require.Equal(t, localURL(boundPort), endpoint.LocalURL)
	}
}

func TestExportDevnetConfigsWritesStandardFiles(t *testing.T) {
	tempRoot := t.TempDir()
	generatedDir := filepath.Join(tempRoot, "op-up-interop-l2-el-sequencer-901-123")
	require.NoError(t, os.MkdirAll(generatedDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(generatedDir, "genesis.json"), []byte(`{"config":{"chainId":901}}`), 0o600))

	cfg := opUpConfig{Dir: t.TempDir()}
	spec := &devnetPreset{Name: "interop"}
	devnet := &runningDevnet{
		ExportDepset: true,
		Contracts: []*contractSet{{
			Network: "L2A",
			ChainID: eth.ChainIDFromUInt64(901),
			Contracts: []contractAddress{{
				Name:    "OptimismPortalProxy",
				Address: common.HexToAddress("0x1234"),
			}},
		}},
	}
	endpoints := []*localEndpoint{{
		devnetEndpoint: &devnetEndpoint{
			Name:    "L2A CL",
			Layer:   "CL",
			ChainID: eth.ChainIDFromUInt64(901),
			RPC:     staticRawRPC{raw: json.RawMessage(`{"dependencies":{"901":{}}}`)},
		},
		LocalURL: "http://localhost:12345",
	}}

	export, err := exportDevnetConfigs(context.Background(), cfg, spec, tempRoot, devnet, endpoints)
	require.NoError(t, err)
	require.Contains(t, export.Dir, filepath.Join(cfg.Dir, "configs", "op-up-interop-"))
	require.FileExists(t, filepath.Join(export.Dir, "manifest.json"))
	require.FileExists(t, filepath.Join(export.Dir, "endpoints.json"))
	require.FileExists(t, filepath.Join(export.Dir, "contracts.json"))
	require.FileExists(t, filepath.Join(export.Dir, "depset.json"))
	require.FileExists(t, filepath.Join(export.Dir, "generated", "op-up-interop-l2-el-sequencer-901-123", "genesis.json"))

	var manifest configExportManifest
	manifestData, err := os.ReadFile(filepath.Join(export.Dir, "manifest.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(manifestData, &manifest))
	require.Equal(t, "interop", manifest.Preset)
	require.Contains(t, manifest.Files, configExportFile{Path: "depset.json", Kind: "dependency-set", Source: "optimism_dependencySet"})
}

func TestRun(t *testing.T) {
	var wg sync.WaitGroup
	defer wg.Wait()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var stderr lockedBuffer
	errCh := make(chan error)
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(errCh)
		if err := run(ctx, []string{"op-up", "--dir", t.TempDir()}, io.Discard, &stderr); err != nil {
			errCh <- err
		}
	}()

	ticker := time.NewTicker(time.Millisecond * 250)
	defer ticker.Stop()
	for {
		select {
		case e := <-errCh:
			require.NoError(t, e)
		case <-ticker.C:
			url := firstL2ELURL(stderr.String())
			if url == "" {
				continue
			}
			client, err := ethclient.DialContext(ctx, url)
			require.NoError(t, err)
			chainID, err := client.ChainID(ctx)
			if err != nil {
				t.Logf("error while querying chain ID, will retry: %s", err)
				continue
			}
			require.Equal(t, sysgo.DefaultL2AID.ToBig(), chainID)
			return
		}
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

var l2ELURLPattern = regexp.MustCompile(`(?m)^\s+L2\s+EL\s+chain=\S+\s+(http://localhost:\d+)\s*$`)

func firstL2ELURL(output string) string {
	match := l2ELURLPattern.FindStringSubmatch(output)
	if len(match) < 2 {
		return ""
	}
	return match[1]
}

type staticRawRPC struct {
	raw json.RawMessage
}

func (s staticRawRPC) Close() {}

func (s staticRawRPC) CallContext(_ context.Context, result any, method string, _ ...any) error {
	if method != "optimism_dependencySet" {
		return errors.New("unexpected method")
	}
	out, ok := result.(*json.RawMessage)
	if !ok {
		return errors.New("unexpected result type")
	}
	*out = append((*out)[:0], s.raw...)
	return nil
}

func (s staticRawRPC) BatchCallContext(context.Context, []rpc.BatchElem) error {
	return errors.New("unexpected batch call")
}

func (s staticRawRPC) Subscribe(context.Context, string, any, ...any) (ethereum.Subscription, error) {
	return nil, errors.New("unexpected subscription")
}

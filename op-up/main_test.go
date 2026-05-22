package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/ethereum-optimism/optimism/op-devstack/sysgo"
	"github.com/ethereum-optimism/optimism/op-service/eth"
	"github.com/ethereum/go-ethereum/ethclient"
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
	require.Len(t, endpoints, 2)

	for _, endpoint := range endpoints {
		boundPort := uint(endpoint.Listener.Addr().(*net.TCPAddr).Port)
		require.NotZero(t, boundPort)
		require.Equal(t, localURL(boundPort), endpoint.LocalURL)
	}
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

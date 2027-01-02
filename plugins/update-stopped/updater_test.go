package main

import (
	"context"
	"errors"
	"io"
	"iter"
	"strings"
	"testing"

	mobyContainer "github.com/moby/moby/api/types/container"
	mobyImage "github.com/moby/moby/api/types/image"
	"github.com/moby/moby/api/types/jsonstream"
	mobyMount "github.com/moby/moby/api/types/mount"
	mobyNetwork "github.com/moby/moby/api/types/network"
	mobyClient "github.com/moby/moby/client"
)

type (
	fakePullResponse struct {
		io.ReadCloser
		waitErr error
	}

	fakeDocker struct {
		list       []mobyContainer.Summary
		inspects   map[string]mobyContainer.InspectResponse
		pulledIDs  map[string]string
		pullErrs   map[string]error
		pullCalls  map[string]int
		wakeOnPull map[string]bool
		wakeState  map[string]*mobyContainer.State
		createErr  error
		onCreate   func()
		removeErrs map[string]error
		renames    [][2]string
		created    []mobyClient.ContainerCreateOptions
		connected  [][2]string
		removed    []string
	}
)

func (f fakePullResponse) JSONMessages(context.Context) iter.Seq2[jsonstream.Message, error] {
	return func(func(jsonstream.Message, error) bool) {}
}

func (f fakePullResponse) Wait(context.Context) error { return f.waitErr }

func (f *fakeDocker) ContainerList(context.Context, mobyClient.ContainerListOptions) (mobyClient.ContainerListResult, error) {
	return mobyClient.ContainerListResult{Items: f.list}, nil
}

func (f *fakeDocker) ContainerInspect(_ context.Context, id string, _ mobyClient.ContainerInspectOptions) (mobyClient.ContainerInspectResult, error) {
	return mobyClient.ContainerInspectResult{Container: f.inspects[id]}, nil
}

func (f *fakeDocker) ContainerRename(ctx context.Context, id string, opts mobyClient.ContainerRenameOptions) (mobyClient.ContainerRenameResult, error) {
	if err := ctx.Err(); err != nil {
		return mobyClient.ContainerRenameResult{}, err
	}
	f.renames = append(f.renames, [2]string{id, opts.NewName})
	return mobyClient.ContainerRenameResult{}, nil
}

func (f *fakeDocker) ContainerCreate(_ context.Context, opts mobyClient.ContainerCreateOptions) (mobyClient.ContainerCreateResult, error) {
	if f.onCreate != nil {
		f.onCreate()
	}
	if f.createErr != nil {
		return mobyClient.ContainerCreateResult{}, f.createErr
	}
	f.created = append(f.created, opts)
	return mobyClient.ContainerCreateResult{ID: "new-" + opts.Name}, nil
}

func (f *fakeDocker) ContainerRemove(_ context.Context, id string, _ mobyClient.ContainerRemoveOptions) (mobyClient.ContainerRemoveResult, error) {
	if err := f.removeErrs[id]; err != nil {
		return mobyClient.ContainerRemoveResult{}, err
	}
	f.removed = append(f.removed, id)
	return mobyClient.ContainerRemoveResult{}, nil
}

func (f *fakeDocker) NetworkConnect(_ context.Context, netID string, opts mobyClient.NetworkConnectOptions) (mobyClient.NetworkConnectResult, error) {
	f.connected = append(f.connected, [2]string{netID, opts.Container})
	return mobyClient.NetworkConnectResult{}, nil
}

func (f *fakeDocker) ImagePull(_ context.Context, ref string, _ mobyClient.ImagePullOptions) (mobyClient.ImagePullResponse, error) {
	if f.pullCalls == nil {
		f.pullCalls = make(map[string]int)
	}
	f.pullCalls[ref]++
	for id, wake := range f.wakeOnPull {
		if wake {
			info := f.inspects[id]
			if info.Config != nil && info.Config.Image == ref {
				if st, ok := f.wakeState[id]; ok {
					info.State = st
				} else {
					info.State = &mobyContainer.State{Running: true}
				}
				f.inspects[id] = info
			}
		}
	}
	return fakePullResponse{
		ReadCloser: io.NopCloser(strings.NewReader("")),
		waitErr:    f.pullErrs[ref],
	}, nil
}

func (f *fakeDocker) ImageInspect(_ context.Context, ref string, _ ...mobyClient.ImageInspectOption) (mobyClient.ImageInspectResult, error) {
	return mobyClient.ImageInspectResult{InspectResponse: mobyImage.InspectResponse{ID: f.pulledIDs[ref]}}, nil
}

func (f *fakeDocker) Close() error { return nil }

func TestUpdateStopped_RecreatesAndPreservesNetworkDeps(t *testing.T) {
	fd := &fakeDocker{
		list: []mobyContainer.Summary{
			{ID: "run1", Names: []string{"/running-app"}, State: mobyContainer.StateRunning},
			{ID: "child1", Names: []string{"/brave-browser"}, State: mobyContainer.StateCreated, Labels: map[string]string{labelComposeProj: "brave"}},
			{ID: "vpn1", Names: []string{"/brave-vpn"}, State: mobyContainer.StateCreated, Labels: map[string]string{labelComposeProj: "brave"}},
			{ID: "optout1", Names: []string{"/pinned-app"}, State: mobyContainer.StateExited, Labels: map[string]string{labelArcaneUpdater: "false"}},
		},
		inspects: map[string]mobyContainer.InspectResponse{
			"vpn1": {
				ID:         "vpn1",
				Image:      "sha256:old-vpn",
				State:      &mobyContainer.State{Running: false},
				HostConfig: &mobyContainer.HostConfig{},
				Config: &mobyContainer.Config{
					Image:  "qmcgaw/gluetun:latest",
					Labels: map[string]string{labelComposeProj: "brave", labelComposeImage: "sha256:old-vpn"},
				},
			},
			"child1": {
				ID:         "child1",
				Image:      "sha256:same-browser",
				State:      &mobyContainer.State{Running: false},
				HostConfig: &mobyContainer.HostConfig{NetworkMode: "container:vpn1"},
				Config: &mobyContainer.Config{
					Image:    "m1k1o/neko:brave",
					Hostname: "child1-host",
					Labels:   map[string]string{labelComposeProj: "brave"},
				},
			},
		},
		pulledIDs: map[string]string{
			"qmcgaw/gluetun:latest": "sha256:new-vpn",
			"m1k1o/neko:brave":      "sha256:same-browser",
		},
	}

	u := &Updater{cli: fd}
	res, err := u.UpdateStopped(t.Context(), Options{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.Errors) != 0 {
		t.Fatalf("unexpected errors: %v", res.Errors)
	}
	if len(fd.created) != 2 {
		t.Fatalf("expected 2 recreated containers, got %d (%v)", len(fd.created), res)
	}
	if fd.created[0].Name != "brave-vpn" || fd.created[1].Name != "brave-browser" {
		t.Fatalf("wrong order: %s then %s", fd.created[0].Name, fd.created[1].Name)
	}
	if got := fd.created[0].Config.Labels[labelComposeImage]; got != "sha256:new-vpn" {
		t.Fatalf("compose image label not updated: %q", got)
	}
	if got := string(fd.created[1].HostConfig.NetworkMode); got != "container:new-brave-vpn" {
		t.Fatalf("child NetworkMode not rewritten: %q", got)
	}
	if got := fd.created[1].Config.Hostname; got != "" {
		t.Fatalf("child Hostname must be cleared for container network mode, got %q", got)
	}
}

func TestUpdateStopped_AbortsIfContainerWakesDuringPull(t *testing.T) {
	fd := &fakeDocker{
		list: []mobyContainer.Summary{
			{ID: "c1", Names: []string{"/actual-server"}, State: mobyContainer.StateExited},
		},
		inspects: map[string]mobyContainer.InspectResponse{
			"c1": {
				ID:     "c1",
				Image:  "sha256:old",
				State:  &mobyContainer.State{Running: false},
				Config: &mobyContainer.Config{Image: "actualbudget/actual-server:latest"},
			},
		},
		pulledIDs:  map[string]string{"actualbudget/actual-server:latest": "sha256:new"},
		wakeOnPull: map[string]bool{"c1": true},
	}

	u := &Updater{cli: fd}
	res, err := u.UpdateStopped(t.Context(), Options{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(fd.created) != 0 || len(fd.removed) != 0 {
		t.Fatalf("should not touch container that woke during pull")
	}
	if len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0], "woke during pull") {
		t.Fatalf("expected woke skip, got %v", res.Skipped)
	}
}

func TestUpdateStopped_RollsBackRenameOnCreateError(t *testing.T) {
	fd := &fakeDocker{
		list: []mobyContainer.Summary{
			{ID: "c1", Names: []string{"/homebox"}, State: mobyContainer.StateExited},
		},
		inspects: map[string]mobyContainer.InspectResponse{
			"c1": {
				ID:     "c1",
				Image:  "sha256:old",
				State:  &mobyContainer.State{Running: false},
				Config: &mobyContainer.Config{Image: "ghcr.io/sysadminsmedia/homebox:latest"},
			},
		},
		pulledIDs: map[string]string{"ghcr.io/sysadminsmedia/homebox:latest": "sha256:new"},
		createErr: errors.New("boom"),
	}

	u := &Updater{cli: fd}
	res, err := u.UpdateStopped(t.Context(), Options{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.Errors) != 1 {
		t.Fatalf("expected 1 error, got %v", res.Errors)
	}
	if len(fd.renames) != 2 || fd.renames[0][1] != "homebox"+backupSuffix || fd.renames[1][1] != "homebox" {
		t.Fatalf("expected rollback rename, got %v", fd.renames)
	}
	if len(fd.removed) != 0 {
		t.Fatalf("must not remove old container when create fails")
	}
}

func TestUpdateStopped_PreservesAnonymousVolumesAndSkipsPinnedDigests(t *testing.T) {
	fd := &fakeDocker{
		list: []mobyContainer.Summary{
			{ID: "c1", Names: []string{"/anon-app"}, State: mobyContainer.StateExited},
			{ID: "c2", Names: []string{"/pinned-digest"}, State: mobyContainer.StateExited},
		},
		inspects: map[string]mobyContainer.InspectResponse{
			"c1": {
				ID:         "c1",
				Image:      "sha256:old",
				State:      &mobyContainer.State{Running: false},
				HostConfig: &mobyContainer.HostConfig{Binds: []string{"named-vol:/data"}},
				Mounts: []mobyContainer.MountPoint{
					{Type: mobyMount.TypeVolume, Name: "named-vol", Destination: "/data", RW: true},
					{Type: mobyMount.TypeVolume, Name: "deadbeef1234", Destination: "/var/lib/app", RW: true},
				},
				Config: &mobyContainer.Config{Image: "example/app:latest"},
			},
			"c2": {
				ID:     "c2",
				Image:  "sha256:abc",
				State:  &mobyContainer.State{Running: false},
				Config: &mobyContainer.Config{Image: "example/app@sha256:11112222"},
			},
		},
		pulledIDs: map[string]string{
			"example/app:latest": "sha256:new",
		},
	}

	u := &Updater{cli: fd}
	res, err := u.UpdateStopped(t.Context(), Options{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(fd.created) != 1 || fd.created[0].Name != "anon-app" {
		t.Fatalf("expected only anon-app recreated, got %+v (res=%+v)", fd.created, res)
	}
	binds := fd.created[0].HostConfig.Binds
	if len(binds) != 2 || binds[0] != "named-vol:/data" || binds[1] != "deadbeef1234:/var/lib/app" {
		t.Fatalf("anonymous volume not preserved in Binds: %v", binds)
	}
}

func TestUpdateStopped_PullStreamErrorMultiNetAndStaleIDCleanup(t *testing.T) {
	oldID := "abcdef1234567890abcdef1234567890"
	shortID := oldID[:12]
	fd := &fakeDocker{
		list: []mobyContainer.Summary{
			{ID: oldID, Names: []string{"/multi-net"}, State: mobyContainer.StateExited},
			{ID: "badpull", Names: []string{"/rate-limited"}, State: mobyContainer.StateExited},
		},
		inspects: map[string]mobyContainer.InspectResponse{
			oldID: {
				ID:         oldID,
				Image:      "sha256:old",
				State:      &mobyContainer.State{Running: false},
				HostConfig: &mobyContainer.HostConfig{},
				Config: &mobyContainer.Config{
					Image:    "example/multi:latest",
					Hostname: shortID,
				},
				NetworkSettings: &mobyContainer.NetworkSettings{
					Networks: map[string]*mobyNetwork.EndpointSettings{
						"alpha": {Aliases: []string{"multi-net", shortID}},
						"beta":  {Aliases: []string{"multi-net", shortID}},
					},
				},
			},
			"badpull": {
				ID:     "badpull",
				Image:  "sha256:old",
				State:  &mobyContainer.State{Running: false},
				Config: &mobyContainer.Config{Image: "example/limited:latest"},
			},
		},
		pulledIDs: map[string]string{
			"example/multi:latest":   "sha256:new",
			"example/limited:latest": "sha256:old",
		},
		pullErrs: map[string]error{
			"example/limited:latest": errors.New("toomanyrequests"),
		},
	}

	u := &Updater{cli: fd}
	res, err := u.UpdateStopped(t.Context(), Options{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.Updated) != 1 || res.Updated[0] != "multi-net" {
		t.Fatalf("expected multi-net updated, got %v", res.Updated)
	}
	if len(res.Errors) != 1 || !strings.Contains(res.Errors[0], "toomanyrequests") {
		t.Fatalf("expected pull stream error, got %v", res.Errors)
	}
	if got := fd.created[0].Config.Hostname; got != "" {
		t.Fatalf("stale shortID hostname not cleared: %q", got)
	}
	if len(fd.created[0].NetworkingConfig.EndpointsConfig) != 1 {
		t.Fatalf("expected 1 primary network in ContainerCreate, got %d", len(fd.created[0].NetworkingConfig.EndpointsConfig))
	}
	if got := fd.created[0].NetworkingConfig.EndpointsConfig["alpha"].Aliases; len(got) != 1 || got[0] != "multi-net" {
		t.Fatalf("stale shortID alias not stripped: %v", got)
	}
	if len(fd.connected) != 1 || fd.connected[0][0] != "beta" || fd.connected[0][1] != "new-multi-net" {
		t.Fatalf("extra network not connected: %v", fd.connected)
	}
}

func TestUpdateStopped_PrimaryNetworkMatchesNetworkMode(t *testing.T) {
	fd := &fakeDocker{
		list: []mobyContainer.Summary{
			{ID: "c1", Names: []string{"/web"}, State: mobyContainer.StateExited},
		},
		inspects: map[string]mobyContainer.InspectResponse{
			"c1": {
				ID:         "c1",
				Image:      "sha256:old",
				State:      &mobyContainer.State{Running: false},
				HostConfig: &mobyContainer.HostConfig{NetworkMode: "z-net"},
				Config:     &mobyContainer.Config{Image: "example/web:latest"},
				NetworkSettings: &mobyContainer.NetworkSettings{
					Networks: map[string]*mobyNetwork.EndpointSettings{
						"alpha": {Aliases: []string{"web"}},
						"z-net": {Aliases: []string{"web-z"}},
					},
				},
			},
		},
		pulledIDs: map[string]string{"example/web:latest": "sha256:new"},
	}

	u := &Updater{cli: fd}
	res, err := u.UpdateStopped(t.Context(), Options{})
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("unexpected error: err=%v res=%+v", err, res)
	}
	if len(fd.created) != 1 {
		t.Fatalf("expected 1 created container, got %d", len(fd.created))
	}
	if _, ok := fd.created[0].NetworkingConfig.EndpointsConfig["z-net"]; !ok {
		t.Fatalf("expected primary network z-net matching NetworkMode, got %+v", fd.created[0].NetworkingConfig.EndpointsConfig)
	}
	if len(fd.connected) != 1 || fd.connected[0][0] != "alpha" || fd.connected[0][1] != "new-web" {
		t.Fatalf("expected alpha connected as extra network, got %v", fd.connected)
	}
}

func TestUpdateStopped_NetworkDepShortIDAndLeadingSlash(t *testing.T) {
	parentID := "11112222333344445555666677778888"
	fd := &fakeDocker{
		list: []mobyContainer.Summary{
			{ID: "child-short", Names: []string{"/a-child-short"}, State: mobyContainer.StateCreated},
			{ID: "child-slash", Names: []string{"/b-child-slash"}, State: mobyContainer.StateCreated},
			{ID: parentID, Names: []string{"/z-vpn"}, State: mobyContainer.StateCreated},
		},
		inspects: map[string]mobyContainer.InspectResponse{
			parentID: {
				ID:         parentID,
				Image:      "sha256:old-vpn",
				State:      &mobyContainer.State{Running: false},
				HostConfig: &mobyContainer.HostConfig{},
				Config:     &mobyContainer.Config{Image: "example/vpn:latest"},
			},
			"child-short": {
				ID:         "child-short",
				Image:      "sha256:same",
				State:      &mobyContainer.State{Running: false},
				HostConfig: &mobyContainer.HostConfig{NetworkMode: mobyContainer.NetworkMode("container:" + parentID[:12])},
				Config:     &mobyContainer.Config{Image: "example/app:latest"},
			},
			"child-slash": {
				ID:         "child-slash",
				Image:      "sha256:same",
				State:      &mobyContainer.State{Running: false},
				HostConfig: &mobyContainer.HostConfig{NetworkMode: "container:/z-vpn"},
				Config:     &mobyContainer.Config{Image: "example/app:latest"},
			},
		},
		pulledIDs: map[string]string{
			"example/vpn:latest": "sha256:new-vpn",
			"example/app:latest": "sha256:same",
		},
	}

	u := &Updater{cli: fd}
	res, err := u.UpdateStopped(t.Context(), Options{})
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("unexpected error: err=%v res=%+v", err, res)
	}
	if len(fd.created) != 3 {
		t.Fatalf("expected 3 created containers, got %d (%+v)", len(fd.created), res)
	}
	if fd.created[0].Name != "z-vpn" {
		t.Fatalf("expected z-vpn recreated first, got %s", fd.created[0].Name)
	}
	for _, c := range fd.created[1:] {
		if got := string(c.HostConfig.NetworkMode); got != "container:new-z-vpn" {
			t.Fatalf("child %s NetworkMode not rewritten: %q", c.Name, got)
		}
	}
}

func TestUpdateStopped_RewiresChildWhenParentRemoveFailsAndChildPullFails(t *testing.T) {
	fd := &fakeDocker{
		list: []mobyContainer.Summary{
			{ID: "child1", Names: []string{"/private-child"}, State: mobyContainer.StateCreated},
			{ID: "vpn1", Names: []string{"/vpn"}, State: mobyContainer.StateCreated},
		},
		inspects: map[string]mobyContainer.InspectResponse{
			"vpn1": {
				ID:         "vpn1",
				Image:      "sha256:old-vpn",
				State:      &mobyContainer.State{Running: false},
				HostConfig: &mobyContainer.HostConfig{},
				Config:     &mobyContainer.Config{Image: "example/vpn:latest"},
			},
			"child1": {
				ID:         "child1",
				Image:      "sha256:old-child",
				State:      &mobyContainer.State{Running: false},
				HostConfig: &mobyContainer.HostConfig{NetworkMode: "container:vpn1"},
				Config:     &mobyContainer.Config{Image: "private.registry/app:latest"},
			},
		},
		pulledIDs: map[string]string{
			"example/vpn:latest": "sha256:new-vpn",
		},
		pullErrs: map[string]error{
			"private.registry/app:latest": errors.New("unauthorized"),
		},
		removeErrs: map[string]error{
			"vpn1": errors.New("remove busy"),
		},
	}

	u := &Updater{cli: fd}
	res, err := u.UpdateStopped(t.Context(), Options{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.Errors) != 2 {
		t.Fatalf("expected 2 errors (vpn remove + child pull), got %v", res.Errors)
	}
	if len(fd.created) != 2 || fd.created[1].Name != "private-child" {
		t.Fatalf("expected private-child still rewired, got %+v", fd.created)
	}
	if got := string(fd.created[1].HostConfig.NetworkMode); got != "container:new-vpn" {
		t.Fatalf("child NetworkMode not rewired after parent remove error: %q", got)
	}
}

func TestUpdateStopped_AbortsOnRestartingOrPausedDuringPull(t *testing.T) {
	fd := &fakeDocker{
		list: []mobyContainer.Summary{
			{ID: "c1", Names: []string{"/restarting-app"}, State: mobyContainer.StateExited},
		},
		inspects: map[string]mobyContainer.InspectResponse{
			"c1": {
				ID:     "c1",
				Image:  "sha256:old",
				State:  &mobyContainer.State{Status: mobyContainer.StateExited},
				Config: &mobyContainer.Config{Image: "example/app:latest"},
			},
		},
		pulledIDs:  map[string]string{"example/app:latest": "sha256:new"},
		wakeOnPull: map[string]bool{"c1": true},
		wakeState:  map[string]*mobyContainer.State{"c1": {Restarting: true, Status: mobyContainer.StateRestarting}},
	}

	u := &Updater{cli: fd}
	res, err := u.UpdateStopped(t.Context(), Options{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(fd.created) != 0 {
		t.Fatalf("must not recreate restarting container")
	}
	if len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0], "woke during pull") {
		t.Fatalf("expected woke skip, got %v", res.Skipped)
	}
}

func TestUpdateStopped_DeduplicatesPullsCleansVolumePathsAndIgnoresBackups(t *testing.T) {
	fd := &fakeDocker{
		list: []mobyContainer.Summary{
			{ID: "c1", Names: []string{"/app-1"}, State: mobyContainer.StateExited},
			{ID: "c2", Names: []string{"/app-2"}, State: mobyContainer.StateExited},
			{ID: "old", Names: []string{"/stale" + backupSuffix}, State: mobyContainer.StateExited},
		},
		inspects: map[string]mobyContainer.InspectResponse{
			"c1": {
				ID:         "c1",
				Image:      "sha256:old",
				State:      &mobyContainer.State{Running: false},
				HostConfig: &mobyContainer.HostConfig{Binds: []string{"named-vol:/data/"}},
				Mounts: []mobyContainer.MountPoint{
					{Type: mobyMount.TypeVolume, Name: "named-vol", Destination: "/data", RW: true},
				},
				Config: &mobyContainer.Config{Image: "example/shared:latest"},
			},
			"c2": {
				ID:     "c2",
				Image:  "sha256:old",
				State:  &mobyContainer.State{Running: false},
				Config: &mobyContainer.Config{Image: "example/shared:latest"},
			},
		},
		pulledIDs: map[string]string{"example/shared:latest": "sha256:new"},
	}

	u := &Updater{cli: fd}
	res, err := u.UpdateStopped(t.Context(), Options{})
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("unexpected error: err=%v res=%+v", err, res)
	}
	if fd.pullCalls["example/shared:latest"] != 1 {
		t.Fatalf("expected 1 deduplicated pull call, got %d", fd.pullCalls["example/shared:latest"])
	}
	if len(res.Skipped) != 0 {
		t.Fatalf("backup container should be ignored, not counted in Skipped: %v", res.Skipped)
	}
	if binds := fd.created[0].HostConfig.Binds; len(binds) != 1 {
		t.Fatalf("expected cleaned bind path not duplicated, got %v", binds)
	}
}

func TestUpdateStopped_HonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	fd := &fakeDocker{
		list: []mobyContainer.Summary{
			{ID: "c1", Names: []string{"/app"}, State: mobyContainer.StateExited},
		},
		inspects: map[string]mobyContainer.InspectResponse{
			"c1": {
				ID:     "c1",
				Image:  "sha256:old",
				State:  &mobyContainer.State{Running: false},
				Config: &mobyContainer.Config{Image: "example/app:latest"},
			},
		},
	}

	u := &Updater{cli: fd}
	_, err := u.UpdateStopped(ctx, Options{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if len(fd.created) != 0 {
		t.Fatalf("must not recreate container on canceled context")
	}
}

func TestApplyRaw_DryRunPrecedenceOverLegacySnakeCase(t *testing.T) {
	var cfg settings
	applyRaw(&cfg, map[string]any{
		"dryRun":  false,
		"dry_run": true,
	})
	if cfg.DryRun {
		t.Fatalf("canonical dryRun=false must take precedence over legacy dry_run=true")
	}

	var legacy settings
	applyRaw(&legacy, map[string]any{
		"dry_run": "true",
	})
	if !legacy.DryRun {
		t.Fatalf("legacy dry_run=true must still work when dryRun is absent")
	}
}

func TestUpdateStopped_RollbackUsesNonCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	fd := &fakeDocker{
		list: []mobyContainer.Summary{
			{ID: "c1", Names: []string{"/app"}, State: mobyContainer.StateExited},
		},
		inspects: map[string]mobyContainer.InspectResponse{
			"c1": {
				ID:     "c1",
				Image:  "sha256:old",
				State:  &mobyContainer.State{Running: false},
				Config: &mobyContainer.Config{Image: "example/app:latest"},
			},
		},
		pulledIDs: map[string]string{"example/app:latest": "sha256:new"},
		onCreate:  cancel,
		createErr: context.Canceled,
	}

	u := &Updater{cli: fd}
	res, err := u.UpdateStopped(ctx, Options{})
	if err != nil {
		t.Fatalf("unexpected top-level error: %v", err)
	}
	if len(res.Errors) != 1 {
		t.Fatalf("expected 1 recreate error, got %v", res.Errors)
	}
	if len(fd.renames) != 2 || fd.renames[1] != [2]string{"c1", "app"} {
		t.Fatalf("expected rollback rename to succeed even after ctx cancel, got %v", fd.renames)
	}
}

func TestUpdateStopped_DryRunPropagatesNetworkDepAndNonNilSlices(t *testing.T) {
	fd := &fakeDocker{
		list: []mobyContainer.Summary{
			{ID: "child11111111", Names: []string{"/child"}, State: mobyContainer.StateExited},
			{ID: "parent1111111", Names: []string{"/parent"}, State: mobyContainer.StateExited},
		},
		inspects: map[string]mobyContainer.InspectResponse{
			"parent1111111": {
				ID:     "parent1111111",
				Image:  "sha256:old-parent",
				State:  &mobyContainer.State{Running: false},
				Config: &mobyContainer.Config{Image: "example/parent:latest"},
			},
			"child11111111": {
				ID:         "child11111111",
				Image:      "sha256:same-child",
				State:      &mobyContainer.State{Running: false},
				Config:     &mobyContainer.Config{Image: "example/child:latest"},
				HostConfig: &mobyContainer.HostConfig{NetworkMode: "container:parent1111111"},
			},
		},
		pulledIDs: map[string]string{
			"example/parent:latest": "sha256:new-parent",
			"example/child:latest":  "sha256:same-child",
		},
	}

	u := &Updater{cli: fd}
	res, err := u.UpdateStopped(t.Context(), Options{DryRun: true})
	if err != nil {
		t.Fatalf("UpdateStopped: %v", err)
	}
	if res.Updated == nil || res.Skipped == nil || res.Errors == nil {
		t.Fatalf("expected non-nil Result slices")
	}
	if len(res.Updated) != 2 || res.Updated[0] != "parent (dry-run)" || res.Updated[1] != "child (dry-run)" {
		t.Fatalf("expected both parent and dependent child in dry-run updated, got %v", res.Updated)
	}
	if len(fd.created) != 0 {
		t.Fatalf("dry-run must not create containers")
	}
}

/**
 * Copyright 2018 Advanced Micro Devices, Inc.  All rights reserved.
 *
 *  Licensed under the Apache License, Version 2.0 (the "License");
 *  you may not use this file except in compliance with the License.
 *  You may obtain a copy of the License at
 *
 *      http://www.apache.org/licenses/LICENSE-2.0
 *
 *  Unless required by applicable law or agreed to in writing, software
 *  distributed under the License is distributed on an "AS IS" BASIS,
 *  WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 *  See the License for the specific language governing permissions and
 *  limitations under the License.
**/

package plugin

import (
	"context"
	"reflect"
	"testing"

	"github.com/ROCm/k8s-device-plugin/internal/pkg/naming"
	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"
)

func TestCountGPUDevFromTopology(t *testing.T) {
	count := countGPUDevFromTopology("../../../testdata/topology-parsing")

	expCount := 2
	if count != expCount {
		t.Errorf("Count was incorrect, got: %d, want: %d.", count, expCount)
	}
}

func gpu(numa int, compute, memory string) map[string]interface{} {
	return map[string]interface{}{
		"numaNode":             numa,
		"computePartitionType": compute,
		"memoryPartitionType":  memory,
	}
}

func productGPU(numa int, compute, memory, deviceID, revisionID string) map[string]interface{} {
	device := gpu(numa, compute, memory)
	device["deviceID"] = deviceID
	device["revisionID"] = revisionID
	return device
}

func bucketSizes(buckets map[string][]*pluginapi.Device) map[string]int {
	sizes := map[string]int{}
	for resource, devs := range buckets {
		sizes[resource] = len(devs)
	}
	return sizes
}

func TestBucketDevices(t *testing.T) {
	products := naming.ProductIndex{
		naming.ProductID{DeviceID: "74A1", RevisionID: "00"}: "gpu-mi300x",
		naming.ProductID{DeviceID: "740F", RevisionID: "02"}: "gpu-mi210",
	}

	tests := []struct {
		name     string
		strategy naming.Strategy
		products naming.ProductIndex
		gpus     map[string]map[string]interface{}
		want     map[string]int
	}{
		{
			name:     "single serves the whole node as one resource",
			strategy: naming.StrategySingle,
			gpus: map[string]map[string]interface{}{
				"0000:01:00.0": gpu(0, "spx", "nps1"),
				"0000:02:00.0": gpu(1, "spx", "nps1"),
			},
			want: map[string]int{"gpu": 2},
		},
		{
			name:     "mixed separates partition styles",
			strategy: naming.StrategyMixed,
			gpus: map[string]map[string]interface{}{
				"0000:01:00.0": gpu(0, "spx", "nps1"),
				"0000:02:00.0": gpu(1, "cpx", "nps4"),
				"0000:03:00.0": gpu(1, "cpx", "nps4"),
			},
			want: map[string]int{"spx_nps1": 1, "cpx_nps4": 2},
		},
		{
			// This GPU used to be keyed into a bucket getResourceList never
			// advertised, so no plugin instance served it and it went unreported.
			name:     "mixed reports an unpartitionable GPU alongside partitioned ones",
			strategy: naming.StrategyMixed,
			gpus: map[string]map[string]interface{}{
				"0000:01:00.0": gpu(0, "cpx", "nps4"),
				"0000:02:00.0": gpu(1, "", ""),
			},
			want: map[string]int{"cpx_nps4": 1, "gpu": 1},
		},
		{
			// One partition style across the node, two products. The removed
			// homogeneous fast path served every device under every registered
			// name, which would have reported all 8 as both MI300X and MI210.
			name:     "product separates products sharing a partition style",
			strategy: naming.StrategyProduct,
			products: products,
			gpus: map[string]map[string]interface{}{
				"0000:01:00.0": productGPU(0, "spx", "nps1", "74A1", "00"),
				"0000:02:00.0": productGPU(0, "spx", "nps1", "74A1", "00"),
				"0000:03:00.0": productGPU(1, "spx", "nps1", "740F", "02"),
			},
			want: map[string]int{"gpu-mi300x-spx-nps1": 2, "gpu-mi210-spx-nps1": 1},
		},
		{
			name:     "product falls back to gpu for a device absent from the table",
			strategy: naming.StrategyProduct,
			products: products,
			gpus: map[string]map[string]interface{}{
				"0000:01:00.0": productGPU(0, "", "", "740F", "02"),
				"0000:02:00.0": productGPU(1, "", "", "74FF", "00"),
			},
			want: map[string]int{"gpu-mi210": 1, "gpu": 1},
		},
		{
			// An untabled part still must not pool a CPX partition with a
			// whole GPU, which is what dropping the style here would do.
			name:     "product keeps the partition style for an untabled device",
			strategy: naming.StrategyProduct,
			products: products,
			gpus: map[string]map[string]interface{}{
				"0000:01:00.0": productGPU(0, "cpx", "nps4", "74FF", "00"),
				"0000:02:00.0": productGPU(1, "", "", "74FF", "00"),
			},
			want: map[string]int{"gpu-cpx-nps4": 1, "gpu": 1},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := bucketSizes(bucketDevices(tt.gpus, tt.strategy, tt.products, 1))
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("bucketDevices() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPhysicalDeviceID(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"0000:be:00.0_replica0", "0000:be:00.0"},
		{"0000:be:00.0_replica5", "0000:be:00.0"},
		{"0000:be:00.0", "0000:be:00.0"},
	}
	for _, tt := range tests {
		if got := physicalDeviceID(tt.in); got != tt.want {
			t.Errorf("physicalDeviceID(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// Allocate must resolve the replica IDs kubelet hands back to the physical
// device entries, or the container is left with only /dev/kfd and no
// /dev/dri render nodes -- which is exactly what makes Vulkan/ROCm workloads
// fall back to the CPU.
func TestAllocateReplicaDevice(t *testing.T) {
	p := &AMDGPUPlugin{
		AMDGPUs: map[string]map[string]interface{}{
			"0000:be:00.0": {"card": 1, "renderD": 128, "devID": "0000:be:00.0", "numaNode": 0},
		},
		Resource: "gpu",
	}
	req := &pluginapi.AllocateRequest{
		ContainerRequests: []*pluginapi.ContainerAllocateRequest{
			{DevicesIDs: []string{"0000:be:00.0_replica3"}},
		},
	}
	resp, err := p.Allocate(context.Background(), req)
	if err != nil {
		t.Fatalf("Allocate() error = %v", err)
	}
	if len(resp.ContainerResponses) != 1 {
		t.Fatalf("Allocate() returned %d container responses, want 1", len(resp.ContainerResponses))
	}
	got := map[string]string{}
	for _, d := range resp.ContainerResponses[0].Devices {
		got[d.ContainerPath] = d.HostPath
	}
	want := map[string]string{
		"/dev/kfd":            "/dev/kfd",
		"/dev/dri/card1":      "/dev/dri/card1",
		"/dev/dri/renderD128": "/dev/dri/renderD128",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Allocate() devices = %v, want %v", got, want)
	}
}

// An ID with no device data must not fabricate device specs; only the
// unconditional /dev/kfd should be returned.
func TestAllocateUnknownDevice(t *testing.T) {
	p := &AMDGPUPlugin{
		AMDGPUs:  map[string]map[string]interface{}{},
		Resource: "gpu",
	}
	req := &pluginapi.AllocateRequest{
		ContainerRequests: []*pluginapi.ContainerAllocateRequest{
			{DevicesIDs: []string{"0000:ff:00.0_replica0"}},
		},
	}
	resp, err := p.Allocate(context.Background(), req)
	if err != nil {
		t.Fatalf("Allocate() error = %v", err)
	}
	devices := resp.ContainerResponses[0].Devices
	if len(devices) != 1 || devices[0].ContainerPath != "/dev/kfd" {
		t.Errorf("Allocate() devices = %v, want only /dev/kfd", devices)
	}
}

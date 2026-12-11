//go:build darwin

package main

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Cocoa -framework WebKit -framework ApplicationServices
#import <Cocoa/Cocoa.h>
#import <ApplicationServices/ApplicationServices.h>

static id g_origWinDelegate = nil;
static NSWindow *g_mainWindow = nil;
static int g_allowRealClose = 0;

@interface DeskflowStudioWinDelegate : NSObject <NSWindowDelegate>
@end

@implementation DeskflowStudioWinDelegate
- (id)forwardingTargetForSelector:(SEL)aSelector {
	return g_origWinDelegate;
}
- (BOOL)windowShouldClose:(NSWindow *)sender {
	if (g_allowRealClose) {
		return YES;
	}
	// Hide window to background on red close button so KVM & localhost bridge keep running;
	// clicking the Dock icon re-opens the window cleanly.
	[sender orderOut:nil];
	return NO;
}
- (void)windowWillClose:(NSNotification *)notification {
	if (g_origWinDelegate && [g_origWinDelegate respondsToSelector:@selector(windowWillClose:)]) {
		[g_origWinDelegate windowWillClose:notification];
	}
}
@end

@interface DeskflowStudioAppDelegate : NSObject <NSApplicationDelegate>
@property (nonatomic, assign) id origAppDelegate;
@end

@implementation DeskflowStudioAppDelegate
- (id)forwardingTargetForSelector:(SEL)aSelector {
	return self.origAppDelegate;
}
- (BOOL)applicationShouldHandleReopen:(NSApplication *)theApplication hasVisibleWindows:(BOOL)flag {
	if (g_mainWindow != nil) {
		[g_mainWindow makeKeyAndOrderFront:nil];
		[NSApp activateIgnoringOtherApps:YES];
	}
	return YES;
}
- (NSApplicationTerminateReply)applicationShouldTerminate:(NSApplication *)sender {
	g_allowRealClose = 1;
	return NSTerminateNow;
}
@end

static void setupMacStudioWindow(void *winPtr) {
	@autoreleasepool {
		[NSApp setActivationPolicy:NSApplicationActivationPolicyRegular];
		NSWindow *w = (NSWindow *)winPtr;
		g_mainWindow = w;
		if (w) {
			g_origWinDelegate = [w delegate];
			[w setDelegate:[[DeskflowStudioWinDelegate alloc] init]];
			[w center];
		}

		id curAppDel = [NSApp delegate];
		if (![curAppDel isKindOfClass:[DeskflowStudioAppDelegate class]]) {
			DeskflowStudioAppDelegate *appDel = [[DeskflowStudioAppDelegate alloc] init];
			appDel.origAppDelegate = curAppDel;
			[NSApp setDelegate:appDel];
		}

		// Standard macOS App menu with Cmd+Q Quit & Cmd+W Hide
		NSMenu *menubar = [[NSMenu alloc] init];
		NSMenuItem *appMenuItem = [[NSMenuItem alloc] init];
		[menubar addItem:appMenuItem];
		NSMenu *appMenu = [[NSMenu alloc] init];
		[appMenu addItemWithTitle:@"Hide Window" action:@selector(performClose:) keyEquivalent:@"w"];
		[appMenu addItem:[NSMenuItem separatorItem]];
		[appMenu addItemWithTitle:@"Quit Deskflow" action:@selector(terminate:) keyEquivalent:@"q"];
		[appMenuItem setSubmenu:appMenu];

		// Edit menu so Cmd+C / Cmd+V / Cmd+A / Cmd+X work inside WKWebView inputs!
		NSMenuItem *editMenuItem = [[NSMenuItem alloc] init];
		[menubar addItem:editMenuItem];
		NSMenu *editMenu = [[NSMenu alloc] initWithTitle:@"Edit"];
		[editMenu addItemWithTitle:@"Cut" action:@selector(cut:) keyEquivalent:@"x"];
		[editMenu addItemWithTitle:@"Copy" action:@selector(copy:) keyEquivalent:@"c"];
		[editMenu addItemWithTitle:@"Paste" action:@selector(paste:) keyEquivalent:@"v"];
		[editMenu addItemWithTitle:@"Select All" action:@selector(selectAll:) keyEquivalent:@"a"];
		[editMenuItem setSubmenu:editMenu];

		[NSApp setMainMenu:menubar];
		[NSApp activateIgnoringOtherApps:YES];
	}
}

static void allowMacWindowRealClose(void) {
	g_allowRealClose = 1;
}

static int ensureMacAccessibilityPrompt(void) {
	if (AXIsProcessTrusted()) {
		return 1;
	}
	const void *keys[] = { kAXTrustedCheckOptionPrompt };
	const void *vals[] = { kCFBooleanTrue };
	CFDictionaryRef opts = CFDictionaryCreate(
		kCFAllocatorDefault, keys, vals, 1,
		&kCFCopyStringDictionaryKeyCallBacks,
		&kCFTypeDictionaryValueCallBacks
	);
	Boolean trusted = AXIsProcessTrustedWithOptions(opts);
	if (opts) CFRelease(opts);
	return trusted ? 1 : 0;
}
*/
import "C"

import (
	"fmt"

	"github.com/webview/webview_go"
)

var requestAppTerminate func()

func runNativeWindow(url string, onBeforeQuit func()) error {
	w := webview.New(false)
	if w == nil {
		return fmt.Errorf("failed to create macOS WKWebView")
	}
	defer func() {
		if onBeforeQuit != nil {
			onBeforeQuit()
		}
		w.Destroy()
	}()

	w.SetTitle("Deskflow Studio")
	w.SetSize(960, 680, webview.HintNone)
	w.Navigate(url)

	C.setupMacStudioWindow(w.Window())
	C.ensureMacAccessibilityPrompt()

	requestAppTerminate = func() {
		C.allowMacWindowRealClose()
		w.Dispatch(func() {
			w.Terminate()
		})
	}

	w.Run()
	return nil
}
